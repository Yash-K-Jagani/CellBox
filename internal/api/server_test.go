package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"cellbox/internal/interpreter"
	"cellbox/internal/sandbox"
	"cellbox/internal/snapshot"
)

type apiFakeDriver struct {
	files map[string][]byte
}

func (f *apiFakeDriver) Name() string                   { return "fake" }
func (f *apiFakeDriver) Ping(ctx context.Context) error { return nil }
func (f *apiFakeDriver) Create(ctx context.Context, cfg sandbox.SandboxConfig) (*sandbox.Sandbox, error) {
	return &sandbox.Sandbox{ID: cfg.ID, Status: sandbox.StatusRunning, CreatedAt: time.Now()}, nil
}
func (f *apiFakeDriver) Exec(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest) (*sandbox.ExecResult, error) {
	return &sandbox.ExecResult{ExitCode: 0, Stdout: "hello\n"}, nil
}
func (f *apiFakeDriver) ExecStream(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest, stdout, stderr io.Writer) (int, error) {
	return 0, nil
}
func (f *apiFakeDriver) ReadFile(ctx context.Context, sb *sandbox.Sandbox, path string) ([]byte, error) {
	return f.files[path], nil
}
func (f *apiFakeDriver) WriteFile(ctx context.Context, sb *sandbox.Sandbox, path string, data []byte, mode uint32) error {
	if f.files == nil {
		f.files = make(map[string][]byte)
	}
	f.files[path] = data
	return nil
}
func (f *apiFakeDriver) ListDir(ctx context.Context, sb *sandbox.Sandbox, path string) ([]sandbox.FileEntry, error) {
	return []sandbox.FileEntry{{Name: "main.py", Path: path + "/main.py"}}, nil
}
func (f *apiFakeDriver) ExportTar(ctx context.Context, sb *sandbox.Sandbox, path string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader([]byte("tar"))), nil
}
func (f *apiFakeDriver) ImportTar(ctx context.Context, sb *sandbox.Sandbox, path string, r io.Reader) error {
	return nil
}
func (f *apiFakeDriver) Destroy(ctx context.Context, sb *sandbox.Sandbox) error { return nil }

func TestAPIServerEndpoints(t *testing.T) {
	drv := &apiFakeDriver{}
	mgr := sandbox.NewManager(drv)
	runner := interpreter.NewRunner(mgr, nil)
	snaps := snapshot.NewManager(mgr, "")
	srv := NewServer(mgr, nil, runner, snaps)

	// Health
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 healthz, got %d", rec.Code)
	}

	// Create sandbox
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/sandboxes", bytes.NewBufferString(`{}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 created, got %d: %s", rec.Code, rec.Body.String())
	}
	var sb sandbox.Sandbox
	if err := json.Unmarshal(rec.Body.Bytes(), &sb); err != nil {
		t.Fatalf("decode sandbox: %v", err)
	}

	// Exec
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/sandboxes/"+sb.ID+"/exec", bytes.NewBufferString(`{"shell":"echo hello"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 exec, got %d: %s", rec.Code, rec.Body.String())
	}

	// Run code
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/code/run", bytes.NewBufferString(`{"language":"python","code":"print(1)"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 code/run, got %d: %s", rec.Code, rec.Body.String())
	}

	// Destroy
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/v1/sandboxes/"+sb.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 delete, got %d", rec.Code)
	}
}
