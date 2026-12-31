# CellBox Architecture

```
Agent / SDK (Python, TS, Go, Rust, C#, MCP)
                   |
                   v
      CellBox Control Plane (Go HTTP/WS/SSE)
  +-----------------------------------------+
  | Auth (API Keys / HS256 JWT / RBAC)      |
  | Rate Limiter / Trace IDs / Budget Caps  |
  | Policy Engine (Images, Cmds, Resources) |
  | Recorder / Artifacts / Collab / Events  |
  +-----------------------------------------+
                   |
       +-----------+-----------+
       v           v           v
   Warm Pool   Workflow DAG  Cluster Router
       |           |           |
       +-----------+-----------+
                   v
   Pluggable Drivers: docker | osbox | podman | k8s | wasm | firecracker | local
```
