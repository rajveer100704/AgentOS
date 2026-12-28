# AgentOS System Limitations & Architectural Constraints

This document outlines the architectural boundaries, system constraints, and resource limits of the AgentOS platform. Reviewing these constraints is critical for capacity planning and production deployment design.

---

## 1. TraceStore Capacity & Memory Bound
*   **Constraint:** The in-process `TraceStore` uses an in-memory ring buffer (default: last 500 traces).
*   **Implication:** Traces are not persistent. Restarting the AgentOS gateway binary immediately clears all trace history from the Observatory dashboard.
*   **Mitigation:** For production setups, enable the Jaeger exporter (`telemetry.exporter: "jaeger"`) to write traces to an external persistent database (Elasticsearch, Cassandra, or Badger).

## 2. UDP Buffer Limits under Stress
*   **Constraint:** HTTP/3 over QUIC utilizes UDP packets. Operating systems (especially Windows and default Linux configurations) enforce tight limits on UDP socket receive/send buffers.
*   **Implication:** Under extreme concurrency stress tests (1000+ streams), UDP packet drops can occur at the OS kernel boundary, triggering high QUIC packet retransmissions or skips.
*   **Mitigation:** Increase the kernel UDP read/write buffer sizes before running high-throughput HTTP/3 servers. For Linux:
    ```bash
    sysctl -w net.core.rmem_max=2500000
    sysctl -w net.core.wmem_max=2500000
    ```

## 3. Software-Level Tenant Isolation
*   **Constraint:** Multi-tenancy is enforced logically via middleware validation using API keys.
*   **Implication:** Tenants share the same Go runtime memory space and CPU cycles. AgentOS does not provide virtualized process-level or container-level tenant isolation.
*   **Mitigation:** If strict tenant isolation is required (e.g. multi-tenant hosting), deploy separate AgentOS replicas in isolated Kubernetes namespaces rather than relying solely on logical tenant keys.

## 4. WASM Policy Latency Overhead
*   **Constraint:** Running custom policy plugins in WASM requires WebAssembly runtime invocation (`wazero`).
*   **Implication:** While Go-native policies execute in under $2\mu\text{s}$, WASM policy invocation incurs compiling/JIT overhead and memory boundary crossing delays (typically 10–50$\mu\text{s}$ per check).
*   **Mitigation:** Keep WASM modules lightweight and use native Go policies (regex/keyword) for high-frequency or simple rule checks.

## 5. Single Binary Fail-Closed Policy
*   **Constraint:** In governance mode, the platform defaults to **fail-closed**.
*   **Implication:** If a policy engine or an upstream dependency (like an external webhook notifier) experiences a deadlock or timeout, the request is blocked.
*   **Mitigation:** Ensure webhook notifier timeouts are tightly bound, and enable break-glass overrides only in development environments.

## 6. Approvals, Evidence and MCP Identity
- **Constraint**: The approval queue lives in memory. After a restart, pending requests and unused approvals must be requested again. Several gateway replicas do not share approvals, so route a client to one replica.
- **Constraint**: An approved call whose answer is lost (timeout, broken connection) may or may not have run. AgentOS then marks the approval `indeterminate` and never repeats the call by itself. Someone has to check the upstream. The header `X-AgentOS-Approval-Id` lets an upstream recognize a repeated call.
- **Constraint**: Without `evidence.archive_dir`, evidence is lost on restart, and once a tenant's chain is full (default 50,000 records or 32 MiB) its MCP calls are refused. With it, files grow until you move them away, and a full disk also stops MCP calls. Records are written before they are acknowledged but not synced to disk one by one, so a power failure can lose the last few.
- **Constraint**: Evidence is redacted by parameter name and by well-known secret formats. A secret with an unusual name and format is recorded.
- **Constraint**: The MCP gateway does not pass the caller's identity on to upstream MCP servers. An upstream sees only the gateway.
- **Constraint**: MCP capabilities are what the configuration declares. AgentOS does not check that a tool declared as `read` only reads.
- **Constraint**: The gRPC gateway (`server.grpc_port`, off by default) does not authenticate callers. Do not expose it. Its evidence goes to the chain without a tenant.
- **Constraint**: `/metrics` is open and has tenant IDs as labels. Restrict who can reach the admin port.
- **Mitigation**: Keep long-lived approvals in the system that owns the data, and let that system authorize the change again when it is made.
