# AgentOS

# AgentOS

### Runtime Governance Platform for Autonomous AI Agents

Secure, observe, and control AI agent actions with policy enforcement, task-scoped credentials, evidence-chain auditing, and human approvals.


[![Go Report Card](https://goreportcard.com/badge/github.com/rajveer100704/AgentOS)](https://goreportcard.com/report/github.com/rajveer100704/AgentOS)
[![License](https://img.shields.io/github/license/rajveer100704/AgentOS)](LICENSE)
[![Go Version](https://img.shields.io/github/go-mod/go-version/rajveer100704/AgentOS)](go.mod)
[![Build Status](https://img.shields.io/github/actions/workflow/status/rajveer100704/AgentOS/ci.yaml?branch=main)](https://github.com/rajveer100704/AgentOS/actions)
[![codecov](https://codecov.io/gh/rajveer100704/AgentOS/branch/main/graph/badge.svg)](https://codecov.io/gh/rajveer100704/AgentOS)
[![Release](https://img.shields.io/github/v/release/rajveer100704/AgentOS)](https://github.com/rajveer100704/AgentOS/releases)

AgentOS is a high-performance runtime governance platform that sits between autonomous AI agents and the tools, models, and systems they interact with. It provides real-time policy enforcement, task-scoped dynamic credential brokering, distributed tracing, evidence-chain auditing, and human-in-the-loop governance.

---

## At a Glance

- **Runtime Governance** for coding agents
- **HTTP/3 Edge Proxy** with 26k+ RPS
- **Task-Scoped Credentials** brokering
- **Approval Workflows** and review queues
- **Evidence Chain Auditing** (tamper-evident)
- **OpenTelemetry Observability** and metrics
- **Kubernetes Native** deployment

---

## Motivation

Modern coding agents can:
* Open pull requests
* Execute arbitrary shell commands
* Query production databases
* Modify cloud infrastructure

Existing AI gateways focus on LLM routing, latency optimization, and cost tracking.

**AgentOS focuses on runtime governance:** ensuring every agent action is authorized, observable, auditable, and reversible. It operates at the protocol boundary, giving you complete control over agent interactions without modifying the agent's internal reasoning loops.

---

## Architecture

```mermaid
graph TD
    %% Define styles
    classDef client fill:#f9f9f9,stroke:#333,stroke-width:1px;
    classDef proxy fill:#e1f5fe,stroke:#0288d1,stroke-width:1px;
    classDef control fill:#f3e5f5,stroke:#7b1fa2,stroke-width:1px;
    classDef dest fill:#efebe9,stroke:#5d4037,stroke-width:1px;
    classDef obs fill:#e8f5e9,stroke:#388e3c,stroke-width:1px;

    %% Nodes
    Agent["AI Agent / Client<br/>(Claude Code, Cursor, etc.)"]:::client
    
    subgraph EdgeProxy["AgentOS Edge Proxy (Go / QUIC)"]
        H3["HTTP/3 & HTTP/2 Listeners"]:::proxy
        Router["Path Router / Load Shedder"]:::proxy
    end
    
    subgraph ControlPlane["AgentOS Control Plane"]
        Policy["Policy Engine<br/>(WASM, Regex, PII Filter)"]:::control
        Cred["Credential Broker<br/>(Task-Scoped Tokens)"]:::control
        Evidence["Evidence Chain<br/>(SHA-256 Ledger)"]:::control
    end
    
    subgraph Dest["Target Systems"]
        LLM["LLM Providers<br/>(Anthropic, OpenAI, etc.)"]:::dest
        Tools["System Tools<br/>(Shell, DB, GitHub APIs)"]:::dest
    end
    
    subgraph Observatory["Observability & Admin"]
        API["Observatory UI & Admin API"]:::obs
        Otel["OpenTelemetry / Prometheus"]:::obs
    end

    %% Flows
    Agent -->|QUIC / TCP| H3
    H3 --> Router
    Router -->|Governance Check| Policy
    Policy -->|1. Authenticate & Filter| Cred
    Cred -->|2. Mint Temporary Tokens| LLM
    Cred -->|2. Mint Temporary Tokens| Tools
    Policy -->|3. Cryptographic Logging| Evidence
    
    %% Observability flows
    Router -.->|Telemetry| Otel
    Policy -.->|Telemetry| Otel
    Evidence -.->|Logs| API
    Otel -.-> API
```

*AgentOS sits between autonomous agents and external systems, enforcing policy, credential boundaries, and auditability at runtime.*

### Core Components

* **Edge Gateway**: Protocol-aware reverse proxy (HTTP/3, HTTP/2, MCP, WebSocket) that intercepts and normalizes all tool calls, database actions, shell executions, and API requests.
* **Policy Engine**: Evaluations layer utilizing keyword blocks, PII filters, regex patterns, and custom WebAssembly (WASM) policy plugins.
* **Credential Broker**: Dynamic broker that mints temporary, task-scoped access tokens (e.g., GitHub App JWTs, AWS STS tokens, Vault credentials) instead of exposing static developer keys.
* **Evidence Chain**: Append-only audit logging engine that constructs cryptographically hash-chained evidence files, rendering tamper-evident session manifests.
* **Approval System**: Interactive review queues utilizing `agentctl` or integrations like Slack and GitHub PR comments for human verification.
* **Observability Stack**: Native OpenTelemetry distributed tracing and Prometheus metric exporters to analyze agent performance and system overhead.
* **Kubernetes Operator**: Reconciles custom resources (Gateways, Providers, Routes, Tenants, Policies) for declarative cloud-scale deployments.

For detailed design specs, see [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

---

## Benchmarks

AgentOS's edge engine is built in Go and optimized for extremely low-latency proxying and governance checks.

* **HTTP/3 (QUIC)**: **26,434 RPS** (P99 63ms)
* **HTTP/2**: **14,265 RPS** (P99 91ms)

*Hardware: AMD Ryzen 5 7530U, Go 1.26, 1000 concurrent streams.*

![Benchmarks](docs/assets/BENCHMARKS.png)

### Governance Pipeline Latency (Microbenchmarks)

Under strict enforcement, the processing latency added by AgentOS to each action envelope is minimal:

| Scenario | p50 | p95 | Ops/sec |
|:---|:---|:---|:---|
| Envelope creation | ~0.4 μs | ~0.5 μs | 2.5M+ |
| Policy evaluate — allow (20 rules) | ~1.2 μs | ~1.5 μs | 847K+ |
| Policy evaluate — block (20 rules, no match) | ~0.7 μs | ~1.0 μs | 1.4M+ |
| Evidence chain record only | ~2.8 μs | ~3.5 μs | 357K+ |
| Policy + evidence chain | ~3.4 μs | ~4.5 μs | 296K+ |
| Full allow (policy + evidence + credential) | ~5.2 μs | ~7.0 μs | 194K+ |
| Review path (policy + queue submit) | ~1.3 μs | ~1.8 μs | 779K+ |
| Envelope SHA-256 hash | ~1.3 μs | ~1.7 μs | 749K+ |

For complete test profiles, refer to [docs/PERFORMANCE.md](docs/PERFORMANCE.md) and [docs/BENCHMARKS.md](docs/BENCHMARKS.md).

---

## Deployment & Observability

### Grafana Dashboard

![Grafana Dashboard](docs/assets/grafana-dashboard.png)

*Real-time metrics tracking requests/sec, P95 latency, rate-limiting, and load shedding statistics.*

### Prometheus Metrics

![Prometheus Metrics](docs/assets/prometheus-metrics.png)

*Prometheus metric query showing policy decisions (`agentos_policy_decisions_total`) and active connections.*

### Observatory Admin UI

![Observatory Admin UI](docs/assets/observability-ui.png)

*The embedded AgentOS Observatory dashboard displaying traces, policy decisions, audit sessions, and active credentials.*

---

## Demo

![Demo](docs/assets/demo.gif)

Run the governance demo locally to see allow/review/block execution flows:

```bash
# Start AgentOS with demo config
make run CONFIG=configs/demo.yaml

# In another terminal, run the interactive demo CLI script
./scripts/demos/demo.sh
```

---

## Underlying Infrastructure Layer

Underneath the governance controller, AgentOS operates a high-performance proxy gateway that supports standard routing, security, and optimization capabilities:

* **Intelligent Routing**: Priority-based fallback chains, round-robin, and canary deployments.
* **PII & System Prompts**: Inline PII masking and team-wide system prompt injection.
* **Semantic Caching**: Cosine-similarity-based embedding cache to optimize provider costs.
* **Adaptive Load Shedding**: Sliding-window rate limiting and three-tier traffic shedding.

For details, see [docs/FEATURES.md](docs/FEATURES.md).

---

## Lessons Learned & Design Tradeoffs

Building a protocol-aware runtime governance engine for high-throughput coding agents forced us to weigh several architectural trade-offs between performance, ease-of-adoption, and absolute security.

### 1. Transport Layer: Why HTTP/3 (QUIC)?
*   **Pros:** Under high concurrency (1000 concurrent streams), HTTP/3 achieved a **85% throughput boost** (26.4k RPS vs 14.2k RPS on HTTP/2) and cut tail latency ($P_{99}$) by **30%**. It completely eliminates head-of-line blocking at the TCP layer and avoids ephemeral socket exhaustion under rapid agent call loops.
*   **Cons & Memory Overhead:** Running QUIC congestion control and stream reassembly in Go user-space (`quic-go`) requires ~400KB of memory buffer per active connection. For resource-constrained edge gateways, this is significantly higher than standard TCP socket buffers.
*   **Alternative Considered:** Standard HTTP/2 was tested but rejected as the primary edge protocol because a single packet drop on a lossy connection stalled all multiplexed agent streams.

### 2. Observability: Why In-Process TraceStore?
*   **Pros:** Zero-dependency out-of-the-box developer experience. Developers run a single binary and inspect distributed tracing spans via the Admin API or CLI immediately without setting up Jaeger, Cassandra, or OpenTelemetry Collector infrastructure.
*   **Cons & Scale Limits:** The TraceStore relies on an in-memory thread-safe ring buffer (capped at 500 trace groups). Traces are lost on process restart, and memory footprint grows statically by ~15MB.
*   **Alternative/Production Strategy:** Parallel OTLP export via standard OpenTelemetry exporters is supported. In production, operators should disable the in-process buffer (`telemetry.in_process: false`) and stream traces to Datadog, Jaeger, or Honeycomb.

### 3. Audit Integrity: Why Append-Only Evidence Chain?
*   **Pros:** Uncompromising historical proof. By hash-chaining envelopes sequentially using SHA-256, any log deletion or retro-active modification is mathematically detectable via verification loops (`agentctl verify`).
*   **Cons & Query Costs:** A raw cryptographic chain cannot be efficiently searched. It requires walking the blocks sequentially.
*   **Hybrid Design:** We split the *integrity verification layer* from the *query interface layer*. AgentOS streams evidence to flat JSONL files for tamper-evident storage (S3 Object Lock / WORM) while asynchronously indexing fields to a relational database (PostgreSQL) purely for fast queries.

---

## Quick Start

### Start Here: Governed PR Writer

Configure a secure boundary around an agent so it can edit code and create PRs, but cannot merge to main, deploy, or execute hazardous commands:

```bash
# Clone the repository
git clone https://github.com/rajveer100704/AgentOS.git
cd AgentOS/starter-kit

# Run the automated developer kit installer
./install-pr-writer.sh
```

The installer builds the binaries, initializes a local policy boundary, runs diagnostics, and guides you on hooking it up to agents:
* [Claude Code Setup](starter-kit/editors/claude-code.md)
* [Cursor Setup](starter-kit/editors/cursor.md)
* [PR Writer Quickstart Guide](starter-kit/QUICKSTART_PR_WRITER.md)
* [Execution Proof Walkthrough](docs/PR_WRITER.md)

For manually deploying the server and testing the edge proxy locally, refer to [docs/GETTING_STARTED.md](docs/GETTING_STARTED.md).

---

## Documentation Links

* **System Architecture & Trust**: [System Design](docs/ARCHITECTURE.md) | [Threat Model](docs/THREAT_MODEL.md) | [System Limitations](docs/SYSTEM_LIMITATIONS.md)
* **Getting Started**: [Quickstart](docs/GETTING_STARTED.md) | [Troubleshooting Guide](docs/TROUBLESHOOTING.md) | [PR Writer Sandbox Walkthrough](docs/PR_WRITER.md)
* **Operations**: [Production Checklist](docs/PRODUCTION_CHECKLIST.md) | [Operations Runbook](docs/OPERATIONS_RUNBOOK.md)
* **API & Integration Guide**: [Configuration YAML](docs/CONFIGURATION.md) | [REST & Admin APIs](docs/API_REFERENCE.md) | [WASM Policy Guide](docs/WASM_PLUGIN_GUIDE.md) | [Roadmap](docs/ROADMAP.md)

---

## Contributing

We welcome contributions. Please refer to [CONTRIBUTING.md](CONTRIBUTING.md), [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md), and [MAINTAINERS.md](MAINTAINERS.md) for guidelines.

---

## License

AgentOS is licensed under the [Apache License 2.0](LICENSE).

---

## Acknowledgments

Built using these high-performance open-source projects:
* [chi](https://github.com/go-chi/chi) — Light, fast Go HTTP router
* [Zap](https://github.com/uber-go/zap) — Structured, blazing fast logger
* [wazero](https://github.com/tetratelabs/wazero) — Zero-dependency WebAssembly runtime for Go
* [OpenTelemetry Go](https://github.com/open-telemetry/opentelemetry-go) — Instrumentation and distributed tracing framework
* [graphql-go](https://github.com/graphql-go/graphql) — GraphQL schema executor for Go
* [Prometheus Client](https://github.com/prometheus/client_golang) — Prometheus metrics collector
