package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cellbox/internal/interpreter"
	"cellbox/internal/sandbox"
	"cellbox/internal/snapshot"
)

type mcpFakeDriver struct{}

func (f *mcpFakeDriver) Name() string                   { return "fake" }
func (f *mcpFakeDriver) Ping(ctx context.Context) error { return nil }
func (f *mcpFakeDriver) Create(ctx context.Context, cfg sandbox.SandboxConfig) (*sandbox.Sandbox, error) {
	return &sandbox.Sandbox{ID: cfg.ID, Status: sandbox.StatusRunning, CreatedAt: time.Now()}, nil
}
func (f *mcpFakeDriver) Exec(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest) (*sandbox.ExecResult, error) {
	return &sandbox.ExecResult{ExitCode: 0, Stdout: "mcp-ok\n"}, nil
}
func (f *mcpFakeDriver) ExecStream(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest, stdout, stderr io.Writer) (int, error) {
	return 0, nil
}
func (f *mcpFakeDriver) ReadFile(ctx context.Context, sb *sandbox.Sandbox, path string) ([]byte, error) {
	return []byte("data"), nil
}
func (f *mcpFakeDriver) WriteFile(ctx context.Context, sb *sandbox.Sandbox, path string, data []byte, mode uint32) error {
	return nil
}
func (f *mcpFakeDriver) ListDir(ctx context.Context, sb *sandbox.Sandbox, path string) ([]sandbox.FileEntry, error) {
	return nil, nil
}
func (f *mcpFakeDriver) ExportTar(ctx context.Context, sb *sandbox.Sandbox, path string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("tar")), nil
}
func (f *mcpFakeDriver) ImportTar(ctx context.Context, sb *sandbox.Sandbox, path string, r io.Reader) error {
	return nil
}
func (f *mcpFakeDriver) Destroy(ctx context.Context, sb *sandbox.Sandbox) error { return nil }

func TestMCPStdioLifecycle(t *testing.T) {
	drv := &mcpFakeDriver{}
	mgr := sandbox.NewManager(drv)
	runner := interpreter.NewRunner(mgr, nil)
	snaps := snapshot.NewManager(mgr, "")
	srv := NewServer(mgr, nil, runner, snaps)

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"sandbox_run_code","arguments":{"language":"python","code":"print(1)"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := srv.Serve(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("Serve failed: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 responses (notification skipped), got %d:\n%s", len(lines), out.String())
	}

	var resp2 rpcResponse
	if err := json.Unmarshal([]byte(lines[1]), &resp2); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	if resp2.Error != nil {
		t.Fatalf("unexpected tools/list error: %+v", resp2.Error)
	}

	var resp3 rpcResponse
	if err := json.Unmarshal([]byte(lines[2]), &resp3); err != nil {
		t.Fatalf("decode tools/call: %v", err)
	}
	if resp3.Error != nil {
		t.Fatalf("unexpected tools/call error: %+v", resp3.Error)
	}

	// Verify HTTP POST /mcp transport
	httpReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":10,"method":"tools/list"}`))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httpReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on POST /mcp, got %d", rec.Code)
	}
}
