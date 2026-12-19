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

	// Specs, Stats, Audit, Web UI
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/specs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 specs, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/stats", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 stats, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/audit", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 audit, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 web ui, got %d", rec.Code)
	}

	// Batch write files
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/sandboxes/"+sb.ID+"/files/batch", bytes.NewBufferString(`{"files":{"a.py":"print(1)","b.py":"print(2)"}}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 batch write, got %d: %s", rec.Code, rec.Body.String())
	}

	// SSE stream exec
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/sandboxes/"+sb.ID+"/exec/stream", bytes.NewBufferString(`{"shell":"echo hi"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 exec/stream, got %d", rec.Code)
	}

	// Bearer auth check
	srv.SetAPIKey("secret-key")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/stats", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer token, got %d", rec.Code)
	}
	authReq := httptest.NewRequest(http.MethodGet, "/v1/stats", nil)
	authReq.Header.Set("Authorization", "Bearer secret-key")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, authReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with bearer token, got %d", rec.Code)
	}
	srv.SetAPIKey("")

	// Destroy
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/v1/sandboxes/"+sb.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 delete, got %d", rec.Code)
	}
}

func TestClusterAutoPlacementAndStickyProxy(t *testing.T) {
	workerDrv := &apiFakeDriver{}
	workerMgr := sandbox.NewManager(workerDrv)
	workerSrv := NewServer(workerMgr, nil, interpreter.NewRunner(workerMgr, nil), snapshot.NewManager(workerMgr, ""))
	workerHTTP := httptest.NewServer(workerSrv)
	defer workerHTTP.Close()

	masterMgr := sandbox.NewManager(&apiFakeDriver{})
	masterSrv := NewServer(masterMgr, nil, interpreter.NewRunner(masterMgr, nil), snapshot.NewManager(masterMgr, ""))
	masterSrv.SetClusterSchedule(true)

	// Register worker on master
	rec := httptest.NewRecorder()
	regBody := `{"id":"w1","addr":"` + workerHTTP.URL + `","driver":"fake","max_sandboxes":10}`
	masterSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/cluster/workers", bytes.NewBufferString(regBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("register worker failed: %d", rec.Code)
	}

	// Create sandbox on master -> should forward to workerHTTP
	rec = httptest.NewRecorder()
	masterSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/sandboxes", bytes.NewBufferString(`{}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 forwarded create, got %d: %s", rec.Code, rec.Body.String())
	}
	var sb sandbox.Sandbox
	_ = json.Unmarshal(rec.Body.Bytes(), &sb)

	// Master should NOT have it locally; worker SHOULD have it; sticky GET on master should proxy to worker
	if len(masterMgr.List()) != 0 || len(workerMgr.List()) != 1 {
		t.Fatalf("expected sandbox on worker only (master=%d worker=%d)", len(masterMgr.List()), len(workerMgr.List()))
	}
	rec = httptest.NewRecorder()
	masterSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/sandboxes/"+sb.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 sticky proxy GET, got %d", rec.Code)
	}
}

func TestPerTenantMaxSandboxesQuota(t *testing.T) {
	mgr := sandbox.NewManager(&apiFakeDriver{})
	srv := NewServer(mgr, nil, interpreter.NewRunner(mgr, nil), snapshot.NewManager(mgr, ""))
	_, tok, err := srv.KeyStore().CreateKey("tenant-q", "operator", 1)
	if err != nil {
		t.Fatalf("CreateKey failed: %v", err)
	}

	req1 := httptest.NewRequest(http.MethodPost, "/v1/sandboxes", bytes.NewBufferString(`{}`))
	req1.Header.Set("Authorization", "Bearer "+tok)
	rec1 := httptest.NewRecorder()
	srv.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusCreated {
		t.Fatalf("expected 201 on first sandbox, got %d", rec1.Code)
	}

	req2 := httptest.NewRequest(http.MethodPost, "/v1/sandboxes", bytes.NewBufferString(`{}`))
	req2.Header.Set("Authorization", "Bearer "+tok)
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on second sandbox exceeding tenant quota, got %d", rec2.Code)
	}
}
