package kernel

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"cellbox/internal/sandbox"
)

type kernelFakeDriver struct {
	execCalls int
}

func (f *kernelFakeDriver) Name() string                   { return "fake" }
func (f *kernelFakeDriver) Ping(ctx context.Context) error { return nil }
func (f *kernelFakeDriver) Create(ctx context.Context, cfg sandbox.SandboxConfig) (*sandbox.Sandbox, error) {
	return &sandbox.Sandbox{ID: cfg.ID, Status: sandbox.StatusRunning, CreatedAt: time.Now()}, nil
}
func (f *kernelFakeDriver) Exec(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest) (*sandbox.ExecResult, error) {
	f.execCalls++
	if strings.Contains(req.Shell, "/health") {
		return &sandbox.ExecResult{ExitCode: 0}, nil
	}
	return &sandbox.ExecResult{
		ExitCode: 0,
		Stdout:   `{"stdout":"42\n","stderr":"","error":""}`,
	}, nil
}
func (f *kernelFakeDriver) ExecStream(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest, stdout, stderr io.Writer) (int, error) {
	return 0, nil
}
func (f *kernelFakeDriver) ReadFile(ctx context.Context, sb *sandbox.Sandbox, path string) ([]byte, error) {
	return nil, nil
}
func (f *kernelFakeDriver) WriteFile(ctx context.Context, sb *sandbox.Sandbox, path string, data []byte, mode uint32) error {
	return nil
}
func (f *kernelFakeDriver) ListDir(ctx context.Context, sb *sandbox.Sandbox, path string) ([]sandbox.FileEntry, error) {
	return nil, nil
}
func (f *kernelFakeDriver) ExportTar(ctx context.Context, sb *sandbox.Sandbox, path string) (io.ReadCloser, error) {
	return nil, nil
}
func (f *kernelFakeDriver) ImportTar(ctx context.Context, sb *sandbox.Sandbox, path string, r io.Reader) error {
	return nil
}
func (f *kernelFakeDriver) Destroy(ctx context.Context, sb *sandbox.Sandbox) error { return nil }

func TestKernelExecAndValidation(t *testing.T) {
	ctx := context.Background()
	drv := &kernelFakeDriver{}
	mgr := sandbox.NewManager(drv)
	sb, err := mgr.Create(ctx, sandbox.SandboxConfig{})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	km := NewManager(mgr)
	if _, err := km.Exec(ctx, ExecRequest{SandboxID: sb.ID, Language: "ruby", Code: "puts 1"}); err == nil {
		t.Fatalf("expected error for unsupported language")
	}

	res, err := km.Exec(ctx, ExecRequest{SandboxID: sb.ID, Language: "python", Code: "x = 42; print(x)"})
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}
	if res.Stdout != "42\n" {
		t.Fatalf("expected 42\\n, got %q", res.Stdout)
	}

	// Second call should reuse started kernel (only 1 extra Exec call, not 2)
	callsBefore := drv.execCalls
	if _, err := km.Exec(ctx, ExecRequest{SandboxID: sb.ID, Language: "python", Code: "print(x)"}); err != nil {
		t.Fatalf("second Exec failed: %v", err)
	}
	if drv.execCalls-callsBefore != 1 {
		t.Fatalf("expected kernel reuse with 1 exec call, got %d", drv.execCalls-callsBefore)
	}
}
