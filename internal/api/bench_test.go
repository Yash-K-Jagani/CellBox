package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"cellbox/internal/audit"
	"cellbox/internal/driver/local"
	"cellbox/internal/interpreter"
	"cellbox/internal/otel"
	"cellbox/internal/sandbox"
	"cellbox/internal/snapshot"
	"cellbox/internal/vault"
)

func BenchmarkAPICodeRunNative(b *testing.B) {
	mgr := sandbox.NewManager(local.NewDriver())
	srv := NewServer(mgr, nil, interpreter.NewRunner(mgr, nil), snapshot.NewManager(mgr, b.TempDir()))
	body := []byte(`{"language":"math","code":"sqrt(144) + 2**3"}`)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/code/run", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
	}
}

func BenchmarkVaultScrub(b *testing.B) {
	v := vault.NewStore()
	_ = v.Set("OPENAI_KEY", "sk-1234567890abcdef", nil)
	_ = v.Set("GITHUB_TOKEN", "ghp_abcdef1234567890", nil)
	sample := "hello world, running computation with no secrets in output"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = v.Scrub(sample)
	}
}

func BenchmarkAuditRecord(b *testing.B) {
	l := audit.NewLogger(500)
	ev := audit.Event{Action: "sandbox.exec", SandboxID: "sb-1", Detail: "exit=0", Status: "ok", DurationMS: 12}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		l.Record(ev)
	}
}

func BenchmarkTraceparentCreate(b *testing.B) {
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _, _, _ = otel.ParseOrCreateTraceparent("")
	}
}
