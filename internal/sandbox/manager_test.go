package sandbox

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockDriver struct {
	mu        sync.Mutex
	files     map[string][]byte
	destroyed map[string]bool
	paused    int
	unpaused  int
	lastReq   ExecRequest
}

func (m *mockDriver) Pause(ctx context.Context, sb *Sandbox) error {
	m.mu.Lock()
	m.paused++
	sb.Status = "paused"
	m.mu.Unlock()
	return nil
}

func (m *mockDriver) Unpause(ctx context.Context, sb *Sandbox) error {
	m.mu.Lock()
	m.unpaused++
	sb.Status = StatusRunning
	m.mu.Unlock()
	return nil
}

func newMockDriver() *mockDriver {
	return &mockDriver{
		files:     make(map[string][]byte),
		destroyed: make(map[string]bool),
	}
}

func (m *mockDriver) Name() string { return "mock" }

func (m *mockDriver) Ping(ctx context.Context) error { return nil }

func (m *mockDriver) Create(ctx context.Context, cfg SandboxConfig) (*Sandbox, error) {
	now := time.Now()
	return &Sandbox{
		ID:        cfg.ID,
		DriverID:  "mock-" + cfg.ID,
		Profile:   cfg.Profile,
		Image:     "cellbox-base:latest",
		Status:    StatusRunning,
		CreatedAt: now,
		ExpiresAt: now.Add(cfg.TTL),
		Config:    cfg,
	}, nil
}

func (m *mockDriver) Exec(ctx context.Context, sb *Sandbox, req ExecRequest) (*ExecResult, error) {
	m.mu.Lock()
	m.lastReq = req
	m.mu.Unlock()
	return &ExecResult{
		ExitCode: 0,
		Stdout:   "ok",
		Duration: 5 * time.Millisecond,
	}, nil
}

func (m *mockDriver) ExecStream(ctx context.Context, sb *Sandbox, req ExecRequest, stdout, stderr io.Writer) (int, error) {
	if stdout != nil {
		_, _ = io.WriteString(stdout, "streamed")
	}
	return 0, nil
}

func (m *mockDriver) ReadFile(ctx context.Context, sb *Sandbox, path string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.files[sb.ID+":"+path]
	if !ok {
		return nil, io.EOF
	}
	return data, nil
}

func (m *mockDriver) WriteFile(ctx context.Context, sb *Sandbox, path string, data []byte, mode uint32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[sb.ID+":"+path] = append([]byte(nil), data...)
	return nil
}

func (m *mockDriver) ListDir(ctx context.Context, sb *Sandbox, path string) ([]FileEntry, error) {
	return []FileEntry{{Name: "hello.py", Path: path + "/hello.py", Size: 12}}, nil
}

func (m *mockDriver) ExportTar(ctx context.Context, sb *Sandbox, path string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("tar-bytes")), nil
}

func (m *mockDriver) ImportTar(ctx context.Context, sb *Sandbox, path string, r io.Reader) error {
	_, err := io.ReadAll(r)
	return err
}

func (m *mockDriver) Destroy(ctx context.Context, sb *Sandbox) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.destroyed[sb.ID] = true
	return nil
}

func TestManagerLifecycle(t *testing.T) {
	ctx := context.Background()
	drv := newMockDriver()
	mgr := NewManager(drv)

	sb, err := mgr.Create(ctx, SandboxConfig{})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if !strings.HasPrefix(sb.ID, "cb-") {
		t.Fatalf("expected cb- prefix, got %q", sb.ID)
	}
	if sb.Config.NetworkMode != NetworkNone {
		t.Fatalf("expected default network none, got %q", sb.Config.NetworkMode)
	}
	if sb.Config.ReadOnlyRootfs == nil || !*sb.Config.ReadOnlyRootfs {
		t.Fatalf("expected ReadOnlyRootfs=true by default")
	}

	got, err := mgr.Get(sb.ID)
	if err != nil || got.ID != sb.ID {
		t.Fatalf("Get failed: %v", err)
	}
	if len(mgr.List()) != 1 {
		t.Fatalf("expected 1 sandbox, got %d", len(mgr.List()))
	}

	// Exec validation
	if _, err := mgr.Exec(ctx, sb.ID, ExecRequest{}); err == nil {
		t.Fatalf("expected error for empty ExecRequest")
	}
	res, err := mgr.Exec(ctx, sb.ID, ExecRequest{Shell: "echo ok"})
	if err != nil || res.ExitCode != 0 || res.Stdout != "ok" {
		t.Fatalf("unexpected Exec result: %+v, err=%v", res, err)
	}
	if drv.lastReq.WorkDir != DefaultWorkspaceDir {
		t.Fatalf("expected default WorkDir %q, got %q", DefaultWorkspaceDir, drv.lastReq.WorkDir)
	}

	// ExecStream
	var buf bytes.Buffer
	code, err := mgr.ExecStream(ctx, sb.ID, ExecRequest{Cmd: []string{"echo", "hi"}}, &buf, nil)
	if err != nil || code != 0 || buf.String() != "streamed" {
		t.Fatalf("unexpected ExecStream: code=%d buf=%q err=%v", code, buf.String(), err)
	}

	// File ops
	if err := mgr.WriteFile(ctx, sb.ID, "/workspace/a.txt", []byte("hello"), 0); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	data, err := mgr.ReadFile(ctx, sb.ID, "/workspace/a.txt")
	if err != nil || string(data) != "hello" {
		t.Fatalf("ReadFile failed: %q err=%v", string(data), err)
	}

	// Destroy
	if err := mgr.Destroy(ctx, sb.ID); err != nil {
		t.Fatalf("Destroy failed: %v", err)
	}
	if !drv.destroyed[sb.ID] {
		t.Fatalf("expected driver.Destroy to be called")
	}
	if _, err := mgr.Get(sb.ID); err == nil {
		t.Fatalf("expected ErrSandboxNotFound after Destroy")
	}
}

func TestManagerReaper(t *testing.T) {
	ctx := context.Background()
	drv := newMockDriver()
	mgr := NewManager(drv)

	sb, err := mgr.Create(ctx, SandboxConfig{TTL: 10 * time.Millisecond})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	mgr.reapExpired(ctx, time.Now().Add(50*time.Millisecond))
	if !drv.destroyed[sb.ID] {
		t.Fatalf("expected expired sandbox to be reaped")
	}
	if len(mgr.List()) != 0 {
		t.Fatalf("expected 0 sandboxes after reap, got %d", len(mgr.List()))
	}
}

func TestIdleAutoPauseAndWake(t *testing.T) {
	ctx := context.Background()
	drv := newMockDriver()
	mgr := NewManager(drv)

	sb, err := mgr.Create(ctx, SandboxConfig{})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	mgr.pauseIdle(ctx, time.Now().Add(5*time.Minute), 1*time.Minute)
	if drv.paused != 1 || sb.Status != "paused" {
		t.Fatalf("expected sandbox to be paused, got paused=%d status=%s", drv.paused, sb.Status)
	}

	// Exec should transparently wake it up
	if _, err := mgr.Exec(ctx, sb.ID, ExecRequest{Shell: "echo wake"}); err != nil {
		t.Fatalf("Exec wake failed: %v", err)
	}
	if drv.unpaused != 1 || sb.Status != StatusRunning {
		t.Fatalf("expected sandbox to be unpaused, got unpaused=%d status=%s", drv.unpaused, sb.Status)
	}
}
