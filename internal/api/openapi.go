package api

import "net/http"

func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	spec := map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":   "CellBox AI Agent Sandbox API",
			"version": "1.0.0",
		},
		"paths": map[string]any{
			"/healthz":                               map[string]any{"get": map[string]any{"summary": "Health check"}},
			"/metrics":                               map[string]any{"get": map[string]any{"summary": "Prometheus metrics"}},
			"/v1/specs":                              map[string]any{"get": map[string]any{"summary": "List sandbox specs"}},
			"/v1/languages":                          map[string]any{"get": map[string]any{"summary": "List supported interpreter languages"}},
			"/v1/policy":                             map[string]any{"get": map[string]any{"summary": "Get active policy"}, "put": map[string]any{"summary": "Update policy"}},
			"/v1/stats":                              map[string]any{"get": map[string]any{"summary": "System statistics"}},
			"/v1/audit":                              map[string]any{"get": map[string]any{"summary": "Recent audit events"}},
			"/v1/sandboxes":                          map[string]any{"get": map[string]any{"summary": "List sandboxes"}, "post": map[string]any{"summary": "Create sandbox"}},
			"/v1/sandboxes/{id}":                     map[string]any{"get": map[string]any{"summary": "Get sandbox"}, "delete": map[string]any{"summary": "Destroy sandbox"}},
			"/v1/sandboxes/{id}/stats":               map[string]any{"get": map[string]any{"summary": "Live sandbox telemetry"}},
			"/v1/sandboxes/{id}/pause":               map[string]any{"post": map[string]any{"summary": "Pause sandbox"}},
			"/v1/sandboxes/{id}/unpause":             map[string]any{"post": map[string]any{"summary": "Unpause sandbox"}},
			"/v1/sandboxes/{id}/exec":                map[string]any{"post": map[string]any{"summary": "Execute command"}},
			"/v1/sandboxes/{id}/exec/stream":         map[string]any{"post": map[string]any{"summary": "Stream command output (SSE)"}},
			"/v1/sandboxes/{id}/tty":                 map[string]any{"get": map[string]any{"summary": "Interactive WebSocket TTY"}},
			"/v1/sandboxes/{id}/kernel/exec":         map[string]any{"post": map[string]any{"summary": "Stateful Python/JS REPL exec"}},
			"/v1/sandboxes/{id}/files":               map[string]any{"get": map[string]any{"summary": "Read file or list dir"}, "post": map[string]any{"summary": "Write file"}},
			"/v1/sandboxes/{id}/files/batch":         map[string]any{"post": map[string]any{"summary": "Batch write files"}},
			"/v1/sandboxes/{id}/snapshots":           map[string]any{"get": map[string]any{"summary": "List snapshots"}, "post": map[string]any{"summary": "Create snapshot"}},
			"/v1/sandboxes/{id}/snapshots/{snapId}/restore": map[string]any{"post": map[string]any{"summary": "Restore snapshot"}},
			"/v1/sandboxes/{id}/fork":                map[string]any{"post": map[string]any{"summary": "Fork sandbox into parallel copies"}},
			"/v1/sandboxes/{id}/git/status":          map[string]any{"get": map[string]any{"summary": "Git status"}},
			"/v1/sandboxes/{id}/git/diff":            map[string]any{"get": map[string]any{"summary": "Git diff"}},
			"/v1/sandboxes/{id}/git/apply":           map[string]any{"post": map[string]any{"summary": "Git apply patch"}},
			"/v1/sandboxes/{id}/git/clone":           map[string]any{"post": map[string]any{"summary": "Git shallow clone"}},
			"/v1/code/run":                           map[string]any{"post": map[string]any{"summary": "Run code snippet"}},
			"/v1/eval":                               map[string]any{"post": map[string]any{"summary": "Run parallel eval suite"}},
			"/v1/templates":                          map[string]any{"get": map[string]any{"summary": "List environment templates"}, "post": map[string]any{"summary": "Save environment template"}},
			"/v1/volumes":                            map[string]any{"get": map[string]any{"summary": "List persistent volumes"}, "post": map[string]any{"summary": "Create persistent volume"}},
			"/v1/volumes/{id}":                       map[string]any{"delete": map[string]any{"summary": "Delete persistent volume"}},
			"/v1/webhooks":                           map[string]any{"get": map[string]any{"summary": "List webhooks"}, "post": map[string]any{"summary": "Register webhook"}},
			"/v1/webhooks/{id}":                      map[string]any{"delete": map[string]any{"summary": "Delete webhook"}},
			"/v1/auth/keys":                          map[string]any{"get": map[string]any{"summary": "List scoped API keys"}, "post": map[string]any{"summary": "Issue scoped API key"}},
			"/v1/auth/keys/{id}":                     map[string]any{"delete": map[string]any{"summary": "Revoke API key"}},
			"/v1/proxy/ca.crt":                       map[string]any{"get": map[string]any{"summary": "Download proxy CA certificate"}},
			"/v1/cluster/workers":                    map[string]any{"get": map[string]any{"summary": "List cluster workers"}, "post": map[string]any{"summary": "Register cluster worker"}},
			"/v1/cluster/summary":                    map[string]any{"get": map[string]any{"summary": "Cluster capacity summary"}},
			"/v1/cluster/fanout":                     map[string]any{"post": map[string]any{"summary": "Run command/code across N parallel sandboxes"}},
			"/v1/cluster/sandboxes":                  map[string]any{"get": map[string]any{"summary": "List sandboxes across all cluster nodes"}, "delete": map[string]any{"summary": "Destroy all sandboxes across cluster"}},
			"/v1/usage":                              map[string]any{"get": map[string]any{"summary": "List tenant usage metering"}},
			"/v1/usage/{tenantId}":                   map[string]any{"get": map[string]any{"summary": "Get tenant usage metering"}},
			"/mcp":                                   map[string]any{"post": map[string]any{"summary": "Streamable HTTP MCP endpoint"}},
		},
	}
	writeJSON(w, http.StatusOK, spec)
}
