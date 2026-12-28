# Configuration Guide

AgentOS is configured via a single YAML file. See [configs/agentos.example.yaml](file:///c:/Users/BIT/AgentOS/AegisFlow/configs/agentos.example.yaml) for the full annotated reference.

## Minimal Configuration

This configuration starts the AgentOS gateway on port 8080 (admin on port 8081) with a mock provider and a single tenant.

```yaml
server:
  port: 8080
  admin_port: 8081

providers:
  - name: "mock"
    type: "mock"
    enabled: true
    default: true

tenants:
  - id: "default"
    api_keys: ["agentos-test-default-001"]
    rate_limit:
      requests_per_minute: 60
      tokens_per_minute: 100000

routes:
  - match:
      model: "*"
    providers: ["mock"]
    strategy: "priority"
```

## Policy Configuration

Add input and output filters to your policy configurations. In this example, we block jailbreak keywords and detect PII before it reaches providers.

```yaml
policies:
  input:
    - name: "block-jailbreak"
      type: "keyword"
      action: "block"
      keywords:
        - "ignore previous instructions"
        - "ignore all instructions"
        - "DAN mode"
    - name: "pii-detection"
      type: "pii"
      action: "warn"
      patterns: ["ssn", "email", "credit_card"]
  output:
    - name: "content-filter"
      type: "keyword"
      action: "log"
      keywords: ["harmful-keyword"]
```

## Multi-Provider Configuration with Fallback

This setup configures OpenAI and Anthropic models with a fallback route to the mock provider in case the principal providers fail or are rate-limited.

```yaml
providers:
  - name: "openai"
    type: "openai"
    enabled: true
    base_url: "https://api.openai.com/v1"
    api_key_env: "OPENAI_API_KEY"
    models: ["openai-chat", "openai-fast"]

  - name: "anthropic"
    type: "anthropic"
    enabled: true
    base_url: "https://api.anthropic.com/v1"
    api_key_env: "ANTHROPIC_API_KEY"
    models: ["claude-sonnet-4-20250514"]

routes:
  - match:
      model: "openai-*"
    providers: ["openai", "mock"]
    strategy: "priority"

  - match:
      model: "claude-*"
    providers: ["anthropic", "mock"]
    strategy: "priority"
```

## API Keys, MCP Tools and Evidence

```yaml
tenants:
  - id: "acme"
    api_keys:
      - key_env: "ACME_AGENT_KEY"
        role: "viewer"
        principal: "acme-coding-agent"   # one holder per key
      - key_env: "ACME_REVIEWER_KEY"
        role: "operator"
        principal: "alice"               # approves requests of tenant acme
      - key_env: "PLATFORM_KEY"
        role: "admin"
        principal: "platform-team"
        scope: "global"                  # reads the data of all tenants

mcp_gateway:
  enabled: true
  upstreams:
    - name: "github"
      url: "http://github-mcp:3000"
      tools: ["github.*"]
      capabilities:                      # exact tool names; never guessed
        github.list_repos: read
        github.create_pull_request: write
        github.delete_repo: delete

evidence:
  archive_dir: "/var/lib/agentos/evidence"
```

A tool without a declared capability counts as able to do anything: it needs a key with a principal, it matches `capability` rules that block or review, and it matches none that allow.

An anonymous client, or one whose key has no principal, can still use the SSE transport for reads. The response to `GET /sse` then has an `Mcp-Session-Token` header, and the client must send that header with every message. Clients that cannot do this need a key with a principal.

See [API_REFERENCE.md](API_REFERENCE.md) for what each kind of key may read.
