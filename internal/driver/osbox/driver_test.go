package osbox

import (
	"context"
	"strings"
	"testing"
	"time"

	"cellbox/internal/sandbox"
)

func TestOSBoxLifecycleEnvAndTimeout(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-secret-host-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "aws-secret")

	ctx := context.Background()
	drv := NewDriver()
	mgr := sandbox.NewManager(drv)

	sb, err := mgr.Create(ctx, sandbox.SandboxConfig{Spec: "strict-interpreter"})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	defer func() { _ = mgr.Destroy(ctx, sb.ID) }()

	// File write/read
	if err := mgr.WriteFile(ctx, sb.ID, "/workspace/hello.py", []byte("import os\nprint(os.environ.get('OPENAI_API_KEY','SAFE'))\n"), 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	// Verify host secrets are scrubbed from child process
	res, err := mgr.Exec(ctx, sb.ID, sandbox.ExecRequest{
		Cmd: []string{"python3", "/workspace/hello.py"},
	})
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}
	if res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != "SAFE" {
		t.Fatalf("expected scrubbed env SAFE, got exit=%d out=%q err=%q", res.ExitCode, res.Stdout, res.Stderr)
	}

	// Verify timeout terminates process via OS Job Object / process group
	t0 := time.Now()
	resTO, err := mgr.Exec(ctx, sb.ID, sandbox.ExecRequest{
		Cmd:     []string{"python3", "-c", "import time\nwhile True: time.sleep(0.05)"},
		Timeout: 250 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Exec timeout returned unexpected err: %v", err)
	}
	if !resTO.TimedOut || time.Since(t0) > 2*time.Second {
		t.Fatalf("expected quick timeout, got timedOut=%v dur=%v", resTO.TimedOut, time.Since(t0))
	}

	// Verify Stats
	st, err := drv.Stats(ctx, sb)
	if err != nil || st.Driver != "osbox" || st.MemoryBytes == 0 {
		t.Fatalf("unexpected stats: %+v err=%v", st, err)
	}
}

func TestOSBoxCustomLimits(t *testing.T) {
	drv := NewDriver()
	mgr := sandbox.NewManager(drv)
	sb, err := mgr.Create(context.Background(), sandbox.SandboxConfig{
		Limits: sandbox.ResourceLimits{MemoryMB: 256, CPUs: 1.0, PIDsLimit: 32},
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	defer func() { _ = mgr.Destroy(context.Background(), sb.ID) }()
	if sb.Config.Limits.MemoryMB != 256 || sb.Config.Limits.PIDsLimit != 32 {
		t.Fatalf("unexpected limits: %+v", sb.Config.Limits)
	}
}
