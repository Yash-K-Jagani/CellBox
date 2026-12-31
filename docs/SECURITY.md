# CellBox Security Model

- **Command & Path Guardrails**: `internal/policy` blocks destructive shell commands (`rm -rf /`, `rm -rf /*`, `mkfs`, fork bombs, `dd of=/dev/`), enforces `ReadOnlyPaths`, `AllowedImages`, `MaxMemoryMB`, `MaxGPUs`, and `MaxTTLSec`.
- **Workspace Containment**: `sandbox.CleanWorkspacePath` prevents directory traversal and null-byte injection across `/workspace`.
- **Egress Allowlisting & Secret Injection**: `internal/proxy` enforces domain allowlists, blocks SSRF to private/metadata IPs, logs egress decisions (`/v1/proxy/egress`), and injects secret headers host-side (`SetSecretHeader`).
- **Secret Vault**: `internal/vault` scrubs raw secret values (`[REDACTED:<NAME>]`) from exec/code outputs and supports AES-256-GCM encrypted export/import.
- **Tamper-Evident Audit Trail**: `internal/audit` maintains a SHA-256 hash chain verifiable via `GET /v1/audit/verify` and exportable as NDJSON via `GET /v1/audit/export`.
- **Multi-Tenant Auth & Budgets**: Scoped API keys, HS256 JWT verification, hierarchical `org/project/tenant` RBAC scopes, per-tenant rate limits, and hard USD budget caps.
