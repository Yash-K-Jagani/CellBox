# CellBox Agent Guide (`AGENTS.md`)

This guide helps AI coding agents install, connect to, and operate **CellBox** safely and efficiently.

## 1. Starting CellBox

```bash
# Build once
go build -ldflags="-s -w" -o cellbox ./cmd/cellbox

# Run with zero Docker (fast local or OS-level isolation)
./cellbox daemon --driver local --addr 127.0.0.1:8080 --pool 2
# or OS-level limits (Windows Job Objects / Linux namespaces + ulimit):
./cellbox daemon --driver os --addr 127.0.0.1:8080 --pool 2
```

## 2. Connecting via MCP

Generate ready-to-paste MCP client configuration:

```bash
./cellbox mcp-config --driver local
```

Available MCP tools include: `sandbox_create`, `sandbox_exec`, `sandbox_kernel_exec`, `sandbox_write_file`, `sandbox_read_file`, `sandbox_batch_write`, `sandbox_list`, `sandbox_fleet_summary`, `sandbox_batch_exec`, `sandbox_batch_destroy`, `sandbox_fork`, `sandbox_snapshot`, `sandbox_restore`, `sandbox_git_status`, `sandbox_git_diff`, `sandbox_git_apply`, `sandbox_clone_repo`, `sandbox_browser`, `sandbox_desktop`, `sandbox_lock`, `sandbox_memory`, `sandbox_run_workflow`, `sandbox_destroy`.

## 3. Recommended Agent Workflow

1. **Create** a sandbox with the right spec (`coding`, `python-dev`, `node-dev`, `strict-interpreter`, `gpu-ml`, etc.) or call `POST /v1/code/run` directly for one-shot snippets.
2. **Coordinate** when multiple agents share a sandbox using `sandbox_lock` (`/locks`) and `sandbox_memory` (`/memory`).
3. **Verify** code changes using `POST /v1/sandboxes/{id}/test` (auto-detects `go`, `pytest`, `npm`, `cargo`).
4. **Checkpoint** risky steps with `snapshot` or fork with `POST /v1/sandboxes/{id}/replay/{seq}/fork`.
5. **Clean up** with `DELETE /v1/sandboxes/{id}` or `POST /v1/sandboxes/batch` (`action: "destroy"`).

## 4. Safety & Guardrails

- Store credentials in `POST /v1/secrets` rather than hardcoding them; CellBox scrubs known secret values from `exec` and `code/run` outputs as `[REDACTED:<NAME>]`.
- Keep workspaces inside `/workspace`; traversal outside `/workspace` is rejected by `CleanWorkspacePath`.
- Inspect `GET /openapi.json` for the live machine-readable API contract.
