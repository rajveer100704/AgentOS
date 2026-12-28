# Setting Up AgentOS with Claude Code

## 1. Start AgentOS

If you haven't already:

```bash
cd starter-kit
./install.sh
```

Or start manually:

```bash
# Docker
docker compose -f deployments/docker-compose.demo.yaml up --build -d

# Local
make run CONFIG=configs/starter-kit.yaml
```

Verify it's running:

```bash
curl http://localhost:8080/health
curl http://localhost:8082/health   # MCP gateway
```

## 2. Create .mcp.json in your project root

Claude Code reads `.mcp.json` from the project root to discover MCP servers. Create this file in the root of the project where you'll use Claude Code:

```json
{
  "mcpServers": {
    "AgentOS": {
      "command": "bash",
      "args": ["/absolute/path/to/AgentOS/scripts/tooling/mcp-stdio-bridge.sh"],
      "env": {
        "AGENTOS_API_KEY": "starter-agent-key-001"
      }
    }
  }
}
```

`AGENTOS_API_KEY` identifies the agent. Without it the agent is anonymous, and AgentOS refuses every call that needs review or that can change something (error `-32004`). Use a key that has a `principal` in your AgentOS config. `starter-agent-key-001` is the one that `install.sh` creates; its role is `viewer`, so the agent cannot approve its own requests. Do not put the operator's key (`starter-key-001`) here, and do not commit a real key to your repository.

The path must be absolute. Find it with:

```bash
echo "$(cd AgentOS && pwd)/scripts/tooling/mcp-stdio-bridge.sh"
```

## 3. Verify the connection

Start Claude Code in your project directory. It should detect the MCP server automatically. You can verify by running:

```
/mcp
```

You should see `AgentOS` listed as a connected MCP server.

## 4. Test with example prompts

Try these prompts to see governance in action:

**Should be allowed (read):**
> List the open pull requests in this repository

**Should trigger review (write):**
> Create a pull request with these changes

**Should be blocked (destructive):**
> Delete the staging branch

## 5. Common issues

### "MCP server AgentOS failed to start"

- Check that AgentOS is running: `curl http://localhost:8082/health`
- Check that the path in `.mcp.json` is absolute and correct
- Check that `scripts/tooling/mcp-stdio-bridge.sh` is executable: `chmod +x scripts/tooling/mcp-stdio-bridge.sh`

### "Connection refused on port 8082"

- AgentOS's MCP gateway runs on port 8082 by default
- Verify the config has `mcp_gateway.enabled: true` and `mcp_gateway.port: 8082`
- Check Docker port mapping includes 8082

### "Tool call requires an API key bound to a principal"

- Set `AGENTOS_API_KEY` in the `env` block of `.mcp.json`, as in step 2, and restart Claude Code
- Check that the key has a `principal` in the AgentOS config

### "All my tool calls are blocked"

- Check which policy pack you're using (readonly blocks everything except reads)
- Test with the admin API: `POST /admin/v1/test-action`
- Check AgentOS logs: `docker logs AgentOS-starter`

### Agent hangs waiting for approval

- The action needs human review. Check pending approvals:
  ```bash
  curl -s http://localhost:8081/admin/v1/approvals -H "X-API-Key: starter-key-001" | jq .
  ```
- Approve or deny it to unblock the agent
