# CellBox

**CellBox** is a local-first, production-ready AI agent sandbox written in Go. It provides hardened Docker/OCI, Firecracker microVM, and zero-Docker local isolation for coding/repo agents and code interpreters—with a warm container pool, HTTPS secret-injecting egress proxy, stateful Python/Node REPL kernels, parallel forking, policy guardrails, WebSocket TTY, MCP server, and an embedded Web Dashboard (**CellBox Studio**).

## Core Capabilities

- **Pluggable Isolation Drivers**:
  - `docker` (`internal/driver/docker`): `--cap-drop=ALL`, `no-new-privileges`, non-root `sandbox` user, read-only rootfs with writable `/workspace` and `/tmp`, CPU/memory/PID limits, live `Stats`, `Pause`/`Unpause`, and `--runtime runsc` (gVisor) / `kata` support.
  - `local` (`internal/driver/local`): Zero-Docker isolated temp-workspace driver for fast local dev and CI.
  - `firecracker` (`internal/driver/firecracker` + `cmd/cellbox-guest`): Linux KVM microVM driver + static guest agent.
- **Warm Pool & Idle Auto-Pause** (`internal/pool`, `internal/sandbox/manager.go`): Pre-warms idle sandboxes with TTL freshness checks, auto-pauses idle sandboxes (`--idle-pause`), and transparently wakes them on `Exec` or file operations.
- **Code Interpreter & Stateful Kernels** (`internal/interpreter`, `internal/kernel`): Run one-shot `python`, `javascript` (`node`), `bash`, and `sh` snippets, or persistent stateful Python/Node REPL kernels (`/v1/sandboxes/{id}/kernel/exec`).
- **HTTPS Secret-Injecting Egress Proxy** (`internal/proxy`): Ephemeral ECDSA CA + selective TLS termination for approved domains, SSRF private/metadata IP blocking, and connection-pooled HTTP transport.
- **Snapshots, Templates & Parallel Forking** (`internal/snapshot`): Gzip-compressed `/workspace` checkpoints, named pre-baked templates (`/v1/templates`), and parallel sandbox forking (`/v1/sandboxes/{id}/fork`).
- **Git Tools & Live Sync** (`internal/api`, `cmd/cellbox`): `git status`, `git diff`, `git apply`, shallow `git clone`, and `cellbox sync <local-dir> <sandbox-id>`.
- **Security, RBAC & Observability** (`internal/policy`, `internal/auth`, `internal/audit`, `internal/events`): Policy-as-code command/path guardrails, scoped multi-tenant RBAC keys (`admin`, `operator`, `readonly`, per-tenant `max_sandboxes`), HMAC-signed webhooks, audit ring buffer + `--state-file` persistence, Prometheus `/metrics`, and OpenAPI 3.1 (`/openapi.json`).
- **Cluster Mode** (`internal/cluster`, `cellbox worker`): Worker registration, least-loaded auto-placement (`--cluster-schedule`), and sticky reverse-proxying.
- **Interfaces**: Embedded **CellBox Studio** Web UI (`/`), HTTP/SSE/WebSocket API, MCP server (`stdio` and `POST /mcp`), Python SDK + `CellBoxToolkit` (`sdk/python`), and TypeScript SDK (`sdk/typescript`).

## Quick Start

```bash
# 1. Build the base Docker image (optional if using --driver local)
docker build -t cellbox-base:latest -f docker/base.Dockerfile .

# 2. Build CellBox
go build -ldflags="-s -w" -o cellbox ./cmd/cellbox

# 3. Verify environment
./cellbox doctor
./cellbox specs

# 4. Run commands or code
./cellbox run -- "git --version && python3 --version && node --version"
./cellbox code --lang python "print(sum(range(10)))"

# 5. Start CellBox Studio + HTTP/SSE/WS/MCP Daemon
./cellbox daemon --addr 127.0.0.1:8080 --pool 2 --allow-domains pypi.org,github.com
```

## MCP Configuration (`stdio` or HTTP)

```json
{
  "mcpServers": {
    "cellbox": {
      "command": "cellbox",
      "args": ["mcp"]
    }
  }
}
```
