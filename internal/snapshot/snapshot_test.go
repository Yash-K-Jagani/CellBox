package snapshot

import (
	"bytes"
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"cellbox/internal/sandbox"
)

type snapFakeDriver struct {
	mu          sync.Mutex
	tarData     []byte
	imported    []byte
	importedDst string
	cleared     bool
}

func (f *snapFakeDriver) Name() string                   { return "fake" }
func (f *snapFakeDriver) Ping(ctx context.Context) error { return nil }
func (f *snapFakeDriver) Create(ctx context.Context, cfg sandbox.SandboxConfig) (*sandbox.Sandbox, error) {
	return &sandbox.Sandbox{ID: cfg.ID, Status: sandbox.StatusRunning, CreatedAt: time.Now()}, nil
}
func (f *snapFakeDriver) Exec(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest) (*sandbox.ExecResult, error) {
	f.mu.Lock()
	f.cleared = true
	f.mu.Unlock()
	return &sandbox.ExecResult{ExitCode: 0}, nil
}
func (f *snapFakeDriver) ExecStream(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest, stdout, stderr io.Writer) (int, error) {
	return 0, nil
}
func (f *snapFakeDriver) ReadFile(ctx context.Context, sb *sandbox.Sandbox, path string) ([]byte, error) {
	return nil, nil
}
func (f *snapFakeDriver) WriteFile(ctx context.Context, sb *sandbox.Sandbox, path string, data []byte, mode uint32) error {
	return nil
}
func (f *snapFakeDriver) ListDir(ctx context.Context, sb *sandbox.Sandbox, path string) ([]sandbox.FileEntry, error) {
	return nil, nil
}
func (f *snapFakeDriver) ExportTar(ctx context.Context, sb *sandbox.Sandbox, path string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(f.tarData)), nil
}
func (f *snapFakeDriver) ImportTar(ctx context.Context, sb *sandbox.Sandbox, path string, r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.imported = b
	f.importedDst = path
	f.mu.Unlock()
	return nil
}
func (f *snapFakeDriver) Destroy(ctx context.Context, sb *sandbox.Sandbox) error { return nil }

func TestSnapshotCreateAndRestore(t *testing.T) {
	ctx := context.Background()
	drv := &snapFakeDriver{tarData: []byte("fake-tar-payload")}
	sbMgr := sandbox.NewManager(drv)
	sb, err := sbMgr.Create(ctx, sandbox.SandboxConfig{})
	if err != nil {
		t.Fatalf("Create sandbox failed: %v", err)
	}

	snapMgr := NewManager(sbMgr, "")
	snap, err := snapMgr.Create(ctx, sb.ID, "before-edit")
	if err != nil {
		t.Fatalf("Create snapshot failed: %v", err)
	}
	if snap.SandboxID != sb.ID || snap.Label != "before-edit" || snap.SizeBytes == 0 {
		t.Fatalf("unexpected snapshot metadata: %+v", snap)
	}
	if len(snapMgr.List(sb.ID)) != 1 {
		t.Fatalf("expected 1 snapshot")
	}

	if err := snapMgr.Restore(ctx, sb.ID, snap.ID); err != nil {
		t.Fatalf("Restore failed: %v", err)
	}
	if !drv.cleared || drv.importedDst != "/" || string(drv.imported) != "fake-tar-payload" {
		t.Fatalf("unexpected restore state: cleared=%v dst=%q data=%q", drv.cleared, drv.importedDst, string(drv.imported))
	}

	if err := snapMgr.Delete(snap.ID); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if len(snapMgr.List(sb.ID)) != 0 {
		t.Fatalf("expected 0 snapshots after delete")
	}

	forks, err := snapMgr.Fork(ctx, sb.ID, 2, sandbox.SandboxConfig{})
	if err != nil {
		t.Fatalf("Fork failed: %v", err)
	}
	if len(forks) != 2 {
		t.Fatalf("expected 2 forks, got %d", len(forks))
	}
}
