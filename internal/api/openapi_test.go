package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"cellbox/internal/driver/local"
	"cellbox/internal/interpreter"
	"cellbox/internal/sandbox"
	"cellbox/internal/snapshot"
)

func TestOpenAPIContract(t *testing.T) {
	mgr := sandbox.NewManager(local.NewDriver())
	srv := NewServer(mgr, nil, interpreter.NewRunner(mgr, nil), snapshot.NewManager(mgr, t.TempDir()))
	req := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /openapi.json returned %d", rec.Code)
	}
	var spec struct {
		OpenAPI string         `json:"openapi"`
		Paths   map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
		t.Fatalf("invalid openapi json: %v", err)
	}
	if spec.OpenAPI != "3.1.0" {
		t.Fatalf("expected OpenAPI 3.1.0, got %s", spec.OpenAPI)
	}
	required := []string{
		"/v1/sandboxes",
		"/v1/sandboxes/summary",
		"/v1/sandboxes/batch",
		"/v1/workflows",
		"/v1/schedules",
		"/v1/secrets",
		"/v1/volumes",
		"/v1/cluster/migrate",
		"/v1/pkgcache/stats",
	}
	for _, p := range required {
		if _, ok := spec.Paths[p]; !ok {
			t.Fatalf("missing required path %q in /openapi.json", p)
		}
	}
}
