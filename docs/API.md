# CellBox API Reference

Base URL: `http://127.0.0.1:8080` (live schema at `GET /openapi.json`).

## Sandboxes & Fleet

| Method | Path | Description |
| --- | --- | --- |
| `POST` | `/v1/sandboxes` | Create sandbox (`spec`, `profile`, `image`, `volume`, `volume_read_only`, `gpus`, `gpu_device_ids`, `secrets`, `limits`, `ttl`) |
| `GET` | `/v1/sandboxes` | List active sandboxes |
| `GET` | `/v1/sandboxes/summary` | Fleet totals (RAM, CPUs, by spec/profile, TTL remaining, recorded frames) |
| `POST` | `/v1/sandboxes/batch` | Parallel `create`, `exec`, or `destroy` |
| `GET` | `/v1/sandboxes/{id}` | Get sandbox details |
| `GET` | `/v1/sandboxes/{id}/stats` | Live telemetry |
| `DELETE` | `/v1/sandboxes/{id}` | Destroy sandbox |
| `POST` | `/v1/sandboxes/{id}/exec` | Run command (`shell` or `cmd`) |
| `POST` | `/v1/sandboxes/{id}/exec/stream` | Stream stdout/stderr via SSE |
| `GET` | `/v1/sandboxes/{id}/tty` | Interactive WebSocket TTY (supports JSON resize frames) |
| `GET` | `/v1/sandboxes/logs/ws` | Multiplexed live sandbox event stream (optional `?sandbox_id=`) |

## Code Interpreter, Kernels & Testing

| Method | Path | Description |
| --- | --- | --- |
| `POST` | `/v1/code/run` | Execute code (pure-Go fast path for 15 utility formats + cached runtimes) |
| `POST` | `/v1/sandboxes/{id}/kernel/exec` | Stateful Python/Node REPL execution |
| `POST` | `/v1/sandboxes/{id}/test` | Auto-detect and run `go`, `pytest`, `npm`, or `cargo` tests |
| `POST` | `/v1/eval` / `/v1/eval/builtin` | Parallel eval suites |

## Files, Artifacts, Snapshots & Replay

| Method | Path | Description |
| --- | --- | --- |
| `GET/POST` | `/v1/sandboxes/{id}/files` | Read/list or write workspace file |
| `POST` | `/v1/sandboxes/{id}/files/batch` | Batch write files |
| `GET/POST` | `/v1/sandboxes/{id}/export` / `import` | Workspace `.tar` streaming |
| `GET/POST` | `/v1/sandboxes/{id}/artifacts` | Artifact capture & SHA-256 provenance |
| `GET/POST` | `/v1/sandboxes/{id}/snapshots` | List or create snapshot (`POST .../restore`, `POST /v1/snapshots/gc`) |
| `POST` | `/v1/sandboxes/{id}/fork` | Parallel sandbox forking |
| `GET` | `/v1/sandboxes/{id}/recording` | Recorded action frames |
| `POST` | `/v1/sandboxes/{id}/replay/{seq}/fork` | Time-travel fork at frame `seq` |

## Workflows, Schedules, Collab & Browser

| Method | Path | Description |
| --- | --- | --- |
| `POST` | `/v1/workflows` | Execute multi-sandbox DAG workflow |
| `GET/POST/DELETE` | `/v1/schedules` | Manage recurring jobs (`POST /v1/schedules/{id}/trigger`) |
| `POST/DELETE` | `/v1/sandboxes/{id}/locks` | Advisory resource locks |
| `GET/POST` | `/v1/sandboxes/{id}/memory` | Shared scratchpad key-value store |
| `POST` | `/v1/sandboxes/{id}/browser` | Browser automation (`navigate`, `extract_dom`, `screenshot`, `cookies`, `localstorage_get/set`, `eval_js`) |
| `POST` | `/v1/sandboxes/{id}/desktop` | GUI mouse/keyboard actions |
| `GET` | `/v1/sandboxes/{id}/preview/{port}/` | Reverse proxy preview URL |

## Volumes, Package Cache, Security & Cluster

| Method | Path | Description |
| --- | --- | --- |
| `GET/POST/DELETE` | `/v1/volumes` | Persistent volumes (`POST .../sync`, `POST .../snapshots`, `POST .../restore`) |
| `GET/PUT` | `/v1/pkgcache/stats`, `/v1/pkgcache/{eco}/{key}` | Shared package cache (`POST .../gc`, `GET .../proxy/{eco}/{key...}`) |
| `GET/POST/DELETE` | `/v1/secrets` | Secret Vault (auto-scrubs outputs) |
| `GET` | `/v1/audit`, `/v1/audit/verify`, `/v1/audit/export` | Hash-chained audit log & NDJSON SIEM export |
| `GET` | `/v1/proxy/egress`, `/v1/proxy/ca.crt` | Proxy egress log & CA cert |
| `GET` | `/v1/usage`, `/v1/usage/{tenantId}/export`, `PUT .../budget` | Metering, CSV/JSON export, hard budget caps |
| `GET/POST` | `/v1/cluster/workers`, `POST .../heartbeat`, `POST /v1/cluster/evict`, `POST /v1/cluster/migrate`, `POST /v1/cluster/drain`, `GET /v1/cluster/autoscale` | Multi-node cluster orchestration |
| `GET` | `/v1/traces`, `/metrics`, `/v1/events/ws` | W3C trace spans, Prometheus histograms, live WS events |
