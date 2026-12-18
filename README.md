# CellBox

**CellBox** is a local-first AI agent sandbox written in Go. It provides hardened Docker/OCI isolation for coding/repo agents and code interpreters, with a warm container pool, egress allowlist proxy, `/workspace` snapshots & rollback, HTTP API, and a stdio MCP server.

## Features

- **Hardened Docker Driver** (`internal/driver/docker`): `--cap-drop=ALL`, `no-new-privileges`, non-root `sandbox` user, read-only rootfs with writable `/workspace` and `/tmp`, CPU/memory/PID limits, and automatic TTL cleanup.
- **Warm Container Pool** (`internal/pool`): Pre-boots idle containers for low-latency acquisition.
- **Code Interpreter & Stateful Kernels** (`internal/interpreter`, `internal/kernel`): Fast `python`, `javascript` (`node`), `bash`, and `sh` snippet execution, plus persistent stateful Python/Node REPL kernels (`/v1/sandboxes/{id}/kernel/exec`).
- **Egress Allowlist Proxy** (`internal/proxy`): Host-side HTTP/CONNECT proxy with domain allowlisting, DNS/IP SSRF blocking (private/loopback/metadata IPs), and optional host-side secret header injection.
- **Workspace Snapshots & Rollback** (`internal/snapshot`): Gzip-compressed `/workspace` checkpoints so agents can rewind safely.
- **Web Dashboard, HTTP/SSE API & MCP Server** (`internal/ui`, `internal/api`, `internal/mcp`): Embedded CellBox Studio UI (`/`), REST + SSE control plane, and both `stdio` + Streamable HTTP (`POST /mcp`) MCP server.
- **Python & TypeScript SDKs** (`sdk/python`, `sdk/typescript`): Zero-dependency clients for driving CellBox sandboxes programmatically.
- **Browser & gVisor Support** (`docker/browser.Dockerfile`, `--runtime runsc`): Playwright/Chromium spec (`browser`) and pluggable OCI runtime flag.

## Quick Start

### 1. Build the Base Sandbox Image

```bash
docker build -t cellbox-base:latest -f docker/base.Dockerfile .
```

### 2. Build CellBox

```bash
go build -o cellbox ./cmd/cellbox
```

### 3. Run Commands or Code

```bash
# Check Docker connectivity
./cellbox ping

# Run an ephemeral shell command
./cellbox run -- "git --version && python3 --version && node --version"

# Run a code snippet
./cellbox code --lang python "print(sum(range(10)))"
```

### 4. Start the HTTP Daemon

```bash
./cellbox daemon --addr 127.0.0.1:8080 --pool 2 --allow-domains pypi.org,github.com
```

### 5. Connect via MCP (stdio)

Point any MCP client (Antigravity, Claude Desktop, Cursor) to:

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
