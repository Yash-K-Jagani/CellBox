# CellBox

**CellBox** is a local-first, high-speed AI agent sandbox platform written in Go. Give any AI coding agent isolated shell access, multi-language code execution, persistent volumes, browser/desktop automation, multi-sandbox DAG workflows, MCP tools, and a built-in web dashboard (**CellBox Studio**) — with zero Docker required for local dev.

---

## Why CellBox?

- **7 Pluggable Drivers**: `docker` (NVIDIA GPU & MIG), `podman`/`containerd`, `k8s`, `osbox` (Windows Job Objects / Linux namespaces + `cgroups v2` + `seccomp`), `wasm` (WASI + in-process section/export inspector), `firecracker` (KVM + jailer + vsock), and `local` (zero-copy hardlink CoW).
- **Agent-Native First**: Ships with an MCP server (`stdio` + `POST /mcp`), [AGENTS.md](AGENTS.md), [llms.txt](llms.txt), OpenAPI 3.1 (`/openapi.json`), and SDKs for **Python**, **TypeScript**, **Go**, **Rust**, and **C#**.
- **Built for Speed**: Pure-Go in-process evaluators for 15 utility formats (`math`, `json`, `csv`, `ini`, `crypto`, `markdown`, `html`, `regex`, `diff`, `xml`, `base64`, `url`, `jwt`, `uuid`, `yaml`), bounded pure-function memo cache, O(1) ring buffers for audit/traces, and zero-allocation secret scrubbing.
- **Hardened by Default**: Command/path policy guardrails, `CleanWorkspacePath` traversal checks, egress allowlist proxy with SSRF protection & host-side secret header injection, AES-256-GCM Secret Vault, hash-chained audit logs, RBAC (`org/project/tenant`), HS256/RS256 JWT auth, rate limits, and hard USD budget caps.

---

## 60-Second Quick Start

```bash
# Build CellBox
go build -ldflags="-s -w" -o cellbox ./cmd/cellbox

# Run a one-shot snippet (no Docker needed)
./cellbox code --driver local --lang math "sqrt(144) + 2**3"

# Start CellBox Studio + HTTP/SSE/WS/MCP daemon
./cellbox daemon --driver local --addr 127.0.0.1:8080 --pool 2

# Inspect live fleet or print MCP config for Cursor / Claude / Antigravity
./cellbox fleet --addr http://127.0.0.1:8080
./cellbox mcp-config --driver local
```

Or install in one command:
- **Linux/macOS**: `scripts/install.sh`
- **Windows (PowerShell)**: `scripts/install.ps1`
- **Docker Compose (+ MinIO)**: `docker compose up -d`

---

## Measured Benchmarks (Go `benchmem`)

| Benchmark | Before | After | Improvement |
| --- | --- | --- | --- |
| `BenchmarkTraceparentCreate` | `1,006 ns/op` (6 allocs) | **`133.6 ns/op`** (1 alloc) | **-86.7%** latency |
| `BenchmarkAuditRecord` | `5,039 ns/op` (11 allocs) | **`774.3 ns/op`** (1 alloc) | **-84.6%** latency, **-90.9%** allocs |
| `BenchmarkRunnerNativeEval` | `1,261 ns/op` (4 allocs) | **`252.4 ns/op`** (2 allocs) | **-80.0%** latency |
| `BenchmarkVaultScrub` | `330.1 ns/op` (1 alloc) | **`130.7 ns/op`** (0 allocs) | **-60.4%** latency, **-100%** allocs |
| `BenchmarkAPICodeRunNative` | `25,815 ns/op` (60 allocs) | **`17,907 ns/op`** (43 allocs) | **-30.6%** latency |

Concurrent load test (`TestConcurrentLoadAndZeroLeaks`, `-race`): **50 parallel sandbox lifecycles** in **0.14s** with **0 errors** and **0 leaks** (`p50=104.6ms`, `p95=119.2ms`).

---

## SDKs & Agent Frameworks

- **Python (`sdk/python`)**: `CellBoxClient`, `AsyncCellBoxClient`, plus adapters for **LangChain**, **Google ADK**, **CrewAI**, **AutoGen**, **LlamaIndex**, and **OpenAI Agents SDK**.
- **TypeScript (`sdk/typescript`)**: `CellBoxClient`, `execStream`, `runWorkflow`, and **Vercel AI SDK** adapter (`src/vercel.ts`).
- **Go (`sdk/go/cellbox`)**, **Rust (`sdk/rust`)**, **C# (`sdk/csharp`)**.

```python
from cellbox import CellBoxClient
from cellbox.integrations import CellBoxLangChainTools, CellBoxADKToolset

client = CellBoxClient("http://127.0.0.1:8080")
with client.sandbox(spec="coding") as sb:
    print(sb.kernel_exec("python", "print(6 * 7)")["stdout"])
    tools = CellBoxLangChainTools(sb).to_langchain_tools()
    adk_tools = CellBoxADKToolset(sb).as_adk_tools()
```

---

## Documentation

- [AGENTS.md](AGENTS.md) — Guide for AI coding agents operating CellBox
- [llms.txt](llms.txt) — Machine-readable project summary
- [docs/API.md](docs/API.md) — Complete REST/WebSocket/MCP endpoint reference
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — System architecture diagram
- [docs/DRIVERS.md](docs/DRIVERS.md) — Driver comparison matrix
- [docs/SECURITY.md](docs/SECURITY.md) — Security model & compliance features

## License

MIT
