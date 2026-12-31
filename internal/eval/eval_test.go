package eval

import (
	"context"
	"io"
	"testing"
	"time"

	"cellbox/internal/sandbox"
)

type evalFakeDriver struct{}

func (f *evalFakeDriver) Name() string                   { return "fake" }
func (f *evalFakeDriver) Ping(ctx context.Context) error { return nil }
func (f *evalFakeDriver) Create(ctx context.Context, cfg sandbox.SandboxConfig) (*sandbox.Sandbox, error) {
	return &sandbox.Sandbox{ID: cfg.ID, Status: sandbox.StatusRunning, CreatedAt: time.Now()}, nil
}
func (f *evalFakeDriver) Exec(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest) (*sandbox.ExecResult, error) {
	if req.Shell == "fail" {
		return &sandbox.ExecResult{ExitCode: 1, Stderr: "failed"}, nil
	}
	return &sandbox.ExecResult{ExitCode: 0, Stdout: "ok"}, nil
}
func (f *evalFakeDriver) ExecStream(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest, stdout, stderr io.Writer) (int, error) {
	return 0, nil
}
func (f *evalFakeDriver) ReadFile(ctx context.Context, sb *sandbox.Sandbox, path string) ([]byte, error) {
	return nil, nil
}
func (f *evalFakeDriver) WriteFile(ctx context.Context, sb *sandbox.Sandbox, path string, data []byte, mode uint32) error {
	return nil
}
func (f *evalFakeDriver) ListDir(ctx context.Context, sb *sandbox.Sandbox, path string) ([]sandbox.FileEntry, error) {
	return nil, nil
}
func (f *evalFakeDriver) ExportTar(ctx context.Context, sb *sandbox.Sandbox, path string) (io.ReadCloser, error) {
	return nil, nil
}
func (f *evalFakeDriver) ImportTar(ctx context.Context, sb *sandbox.Sandbox, path string, r io.Reader) error {
	return nil
}
func (f *evalFakeDriver) Destroy(ctx context.Context, sb *sandbox.Sandbox) error { return nil }

func TestEvalRunnerParallel(t *testing.T) {
	mgr := sandbox.NewManager(&evalFakeDriver{})
	runner := NewRunner(mgr)

	rep := runner.Run(context.Background(), Suite{
		Name:        "smoke",
		Concurrency: 2,
		Tasks: []Task{
			{Name: "t1", Files: map[string]string{"a.py": "print(1)"}, CheckCmd: "pass"},
			{Name: "t2", CheckCmd: "fail"},
		},
	})
	if rep.Total != 2 || rep.Passed != 1 || rep.Failed != 1 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	bs := BuiltinSuite()
	if len(bs.Tasks) < 3 {
		t.Fatalf("expected at least 3 builtin eval tasks, got %d", len(bs.Tasks))
	}
}
