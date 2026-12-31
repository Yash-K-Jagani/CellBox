# CellBox

**CellBox** is a local-first, high-speed AI agent sandbox platform written in Go. It provides hardened Docker/OCI (including NVIDIA GPU passthrough), OS-level isolation (`osbox` with Windows Job Objects & Linux process/ulimit caps), WASI/WebAssembly (`wasm`), Firecracker microVM, and zero-Docker local isolation—with a warm pool, pure-Go in-process evaluators, stateful Python/Node REPL kernels, persistent volumes & S3 snapshots, headless browser automation, secret vault scrubbing, multi-sandbox DAG workflows, scheduled jobs, MCP server, and **CellBox Studio** Web UI.

## Core Capabilities

- **Pluggable Isolation Drivers**:
  - `docker` (`internal/driver/docker`): `--cap-drop=ALL`, `no-new-privileges`, read-only rootfs, CPU/memory/PID limits, NVIDIA GPU `DeviceRequests` (`gpu-ml` spec), live `Stats`, `Pause`/`Unpause`, and `--runtime runsc` (gVisor) / `kata`.
  - `os` / `osbox` (`internal/driver/osbox`): Zero-Docker OS-level isolation with Windows Job Objects (RAM, active PIDs, UI restrictions, kill-on-close), Linux `ulimit`/process-group isolation, and scrubbed host secrets.
  - `wasm` (`internal/driver/wasm`): WASI / WebAssembly sandbox driver with per-sandbox `/workspace` isolation and built-in binary validation (`wasm-validate`).
  - `local` (`internal/driver/local`): Fast zero-Docker isolated temp-workspace driver with cached root path resolution.
  - `firecracker` (`internal/driver/firecracker` + `cmd/cellbox-guest`): Linux KVM microVM driver + static guest agent.
- **High-Speed Code Interpreter & Stateful Kernels** (`internal/interpreter`, `internal/kernel`):
  - Pure-Go in-process evaluators (`math`, `json`, `csv`, `ini`, `crypto`, `markdown`, `html`, `regex`, `diff`, `xml`, `base64`, `url`, `jwt`, `uuid`, `yaml`) executing in microseconds.
  - Pre-warmed `FastPool` workers + parallel content-addressed `CompileCache` + stateful Python/Node REPL kernels (`/v1/sandboxes/{id}/kernel/exec`).
- **Multi-Sandbox Fleet, Workflows & Scheduling**:
  - Fleet overview (`GET /v1/sandboxes/summary`) and parallel batch operations (`POST /v1/sandboxes/batch` for `create`/`exec`/`destroy`).
  - Multi-sandbox DAG workflow runner (`POST /v1/workflows`) and recurring scheduled jobs (`POST /v1/schedules`, `schedule.Start`).
  - Multi-agent coordination (`POST /v1/sandboxes/{id}/locks`, `POST /v1/sandboxes/{id}/memory`).
- **Browser, Preview Proxy, Vault & Time-Travel Replay**:
  - Headless Chromium/Edge & HTTP+DOM browser automation (`POST /v1/sandboxes/{id}/browser`).
  - Reverse-proxied live preview URLs (`/v1/sandboxes/{id}/preview/{port}/`).
  - Secret Vault (`POST /v1/secrets`) with automatic `[REDACTED:<NAME>]` scrubbing on outputs.
  - Session recorder (`GET /v1/sandboxes/{id}/recording`) and Time-Travel Fork-at-Frame (`POST /v1/sandboxes/{id}/replay/{seq}/fork`).
- **Volumes, S3 Snapshots, Package Cache & Cluster Mode**:
  - Persistent volumes (`/v1/volumes`, `/v1/volumes/{id}/sync` to S3/MinIO) and S3 SigV4 snapshot backend (`POST /v1/snapshots/gc`).
  - Shared read-through package cache (`/v1/pkgcache/{ecosystem}/{key}`, `/v1/pkgcache/gc`) and pre-built Dockerfiles (`images/`).
  - Multi-node cluster registry (`cellbox worker`), heartbeats, stale eviction (`/v1/cluster/evict`), and live sandbox migration (`/v1/cluster/migrate`).
- **Observability, Security & Studio UI**:
  - Scoped RBAC keys, per-tenant rate-limit quotas, `X-CellBox-Trace-ID` headers, HMAC-signed webhooks with retries, real-time `/v1/events/ws` stream, Prometheus `/metrics` histograms, OpenAPI 3.1 (`/openapi.json`), and `--state-file` persistence.
  - **CellBox Studio** (`/`): Shell SSE, Interactive WS TTY with resize, Code Interpreter, Multi-Cell Notebook, Files + Tar Export/Import, Eval Runner, Replay + Fork-at-Frame, Fleet, Browser, Preview iframe, Secrets & Schedules.

## Quick Start

```bash
# Build CellBox
go build -ldflags="-s -w" -o cellbox ./cmd/cellbox

# Verify environment and list specs
./cellbox doctor
./cellbox specs

# Run commands or code (use --driver local or --driver os without Docker)
./cellbox run --driver os -- "python3 --version"
./cellbox code --driver local --lang math "sqrt(144) + 2**3"

# Start CellBox Studio + HTTP/SSE/WS/MCP Daemon
./cellbox daemon --driver local --addr 127.0.0.1:8080 --pool 2

# Inspect live fleet or generate MCP client config
./cellbox fleet --addr http://127.0.0.1:8080
./cellbox mcp-config --driver local
```

## SDKs & Agent Integrations

- **Python (`sdk/python`)**: `CellBoxClient`, `AsyncCellBoxClient`, `CellBoxToolkit`, `CellBoxLangChainTools`, and `CellBoxADKToolset` (Google ADK).
- **TypeScript (`sdk/typescript`)**: `CellBoxClient` with `execStream`, `runWorkflow`, `batchCreateSandboxes`, `batchExecSandboxes`, and `getRecording`.

```python
from cellbox import CellBoxClient
from cellbox.integrations import CellBoxLangChainTools, CellBoxADKToolset

client = CellBoxClient("http://127.0.0.1:8080")
with client.sandbox(spec="coding") as sb:
    print(sb.kernel_exec("python", "print(6 * 7)")["stdout"])
    lc_tools = CellBoxLangChainTools(sb).to_langchain_tools()
    adk_tools = CellBoxADKToolset(sb).as_adk_tools()
```
