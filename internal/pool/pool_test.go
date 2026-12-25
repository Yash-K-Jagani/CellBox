package pool

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"cellbox/internal/sandbox"
)

type stubDriver struct {
	mu      sync.Mutex
	created int
}

func (s *stubDriver) Name() string                   { return "stub" }
func (s *stubDriver) Ping(ctx context.Context) error { return nil }
func (s *stubDriver) Create(ctx context.Context, cfg sandbox.SandboxConfig) (*sandbox.Sandbox, error) {
	s.mu.Lock()
	s.created++
	s.mu.Unlock()
	return &sandbox.Sandbox{
		ID:        cfg.ID,
		DriverID:  "stub-" + cfg.ID,
		Profile:   cfg.Profile,
		Status:    sandbox.StatusRunning,
		CreatedAt: time.Now(),
	}, nil
}
func (s *stubDriver) Exec(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest) (*sandbox.ExecResult, error) {
	return &sandbox.ExecResult{}, nil
}
func (s *stubDriver) ExecStream(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest, stdout, stderr io.Writer) (int, error) {
	return 0, nil
}
func (s *stubDriver) ReadFile(ctx context.Context, sb *sandbox.Sandbox, path string) ([]byte, error) {
	return nil, nil
}
func (s *stubDriver) WriteFile(ctx context.Context, sb *sandbox.Sandbox, path string, data []byte, mode uint32) error {
	return nil
}
func (s *stubDriver) ListDir(ctx context.Context, sb *sandbox.Sandbox, path string) ([]sandbox.FileEntry, error) {
	return nil, nil
}
func (s *stubDriver) ExportTar(ctx context.Context, sb *sandbox.Sandbox, path string) (io.ReadCloser, error) {
	return nil, nil
}
func (s *stubDriver) ImportTar(ctx context.Context, sb *sandbox.Sandbox, path string, r io.Reader) error {
	return nil
}
func (s *stubDriver) Destroy(ctx context.Context, sb *sandbox.Sandbox) error { return nil }

func TestPoolWarmAcquireAndClose(t *testing.T) {
	ctx := context.Background()
	drv := &stubDriver{}
	mgr := sandbox.NewManager(drv)
	p := New(mgr, Config{
		SizePerProfile: 2,
		Profiles:       []string{sandbox.ProfileCoding},
	})

	p.Start(ctx)

	// Wait briefly for async pre-warm
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if p.IdleCount(sandbox.ProfileCoding) == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if p.IdleCount(sandbox.ProfileCoding) != 2 {
		t.Fatalf("expected 2 idle sandboxes, got %d", p.IdleCount(sandbox.ProfileCoding))
	}

	sb, err := p.Acquire(ctx, sandbox.SandboxConfig{Profile: sandbox.ProfileCoding})
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	if err := p.Release(ctx, sb.ID); err != nil {
		t.Fatalf("Release failed: %v", err)
	}

	if err := p.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if p.IdleCount(sandbox.ProfileCoding) != 0 {
		t.Fatalf("expected 0 idle after Close, got %d", p.IdleCount(sandbox.ProfileCoding))
	}
}

func BenchmarkPoolAcquireRelease(b *testing.B) {
	ctx := context.Background()
	mgr := sandbox.NewManager(&stubDriver{})
	p := New(mgr, Config{SizePerProfile: 8, Profiles: []string{sandbox.ProfileCoding}})
	p.Start(ctx)
	defer func() { _ = p.Close(ctx) }()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sb, err := p.Acquire(ctx, sandbox.SandboxConfig{Profile: sandbox.ProfileCoding})
		if err != nil {
			b.Fatal(err)
		}
		_ = p.Release(ctx, sb.ID)
	}
}
