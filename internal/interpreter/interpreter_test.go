package interpreter

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"cellbox/internal/sandbox"
)

type fakeDriver struct {
	writtenPath string
	writtenCode string
	lastCmd     []string
}

func (f *fakeDriver) Name() string                   { return "fake" }
func (f *fakeDriver) Ping(ctx context.Context) error { return nil }
func (f *fakeDriver) Create(ctx context.Context, cfg sandbox.SandboxConfig) (*sandbox.Sandbox, error) {
	return &sandbox.Sandbox{
		ID:        cfg.ID,
		DriverID:  "fake-" + cfg.ID,
		Status:    sandbox.StatusRunning,
		CreatedAt: time.Now(),
	}, nil
}
func (f *fakeDriver) Exec(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest) (*sandbox.ExecResult, error) {
	f.lastCmd = req.Cmd
	return &sandbox.ExecResult{ExitCode: 0, Stdout: "42\n"}, nil
}
func (f *fakeDriver) ExecStream(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest, stdout, stderr io.Writer) (int, error) {
	return 0, nil
}
func (f *fakeDriver) ReadFile(ctx context.Context, sb *sandbox.Sandbox, path string) ([]byte, error) {
	return nil, nil
}
func (f *fakeDriver) WriteFile(ctx context.Context, sb *sandbox.Sandbox, path string, data []byte, mode uint32) error {
	f.writtenPath = path
	f.writtenCode = string(data)
	return nil
}
func (f *fakeDriver) ListDir(ctx context.Context, sb *sandbox.Sandbox, path string) ([]sandbox.FileEntry, error) {
	return nil, nil
}
func (f *fakeDriver) ExportTar(ctx context.Context, sb *sandbox.Sandbox, path string) (io.ReadCloser, error) {
	return nil, nil
}
func (f *fakeDriver) ImportTar(ctx context.Context, sb *sandbox.Sandbox, path string, r io.Reader) error {
	return nil
}
func (f *fakeDriver) Destroy(ctx context.Context, sb *sandbox.Sandbox) error { return nil }

func TestRunnerPythonAndValidation(t *testing.T) {
	ctx := context.Background()
	drv := &fakeDriver{}
	mgr := sandbox.NewManager(drv)
	runner := NewRunner(mgr, nil)

	if _, err := runner.Run(ctx, CodeRequest{Language: "brainfuck", Code: "+++"}); err == nil {
		t.Fatalf("expected error for unsupported language")
	}
	if len(SupportedLanguages()) < 12 {
		t.Fatalf("expected at least 12 supported languages, got %d", len(SupportedLanguages()))
	}
	if _, err := runner.Run(ctx, CodeRequest{Language: "python", Code: "   "}); err == nil {
		t.Fatalf("expected error for empty code")
	}

	res, err := runner.Run(ctx, CodeRequest{
		Language: "python",
		Code:     "print(6 * 7)",
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.ExitCode != 0 || res.Stdout != "42\n" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(drv.lastCmd) != 4 || drv.lastCmd[0] != "python3" || drv.lastCmd[2] != "-c" {
		t.Fatalf("unexpected inline exec cmd: %v", drv.lastCmd)
	}

	// Large snippet (>4KB) should fall back to WriteFile
	bigCode := strings.Repeat("x = 1\n", 800)
	if _, err := runner.Run(ctx, CodeRequest{Language: "python", Code: bigCode}); err != nil {
		t.Fatalf("Run bigCode failed: %v", err)
	}
	if !strings.HasSuffix(drv.writtenPath, ".py") || drv.writtenCode != bigCode {
		t.Fatalf("expected WriteFile fallback for >4KB code, got %s", drv.writtenPath)
	}
}
