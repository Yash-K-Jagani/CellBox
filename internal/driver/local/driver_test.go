package local

import (
	"context"
	"testing"

	"cellbox/internal/sandbox"
)

func TestLocalDriverLifecycle(t *testing.T) {
	ctx := context.Background()
	drv := NewDriver()
	mgr := sandbox.NewManager(drv)

	sb, err := mgr.Create(ctx, sandbox.SandboxConfig{})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	defer func() { _ = mgr.Destroy(ctx, sb.ID) }()

	if err := mgr.WriteFile(ctx, sb.ID, "/workspace/hello.txt", []byte("local-ok"), 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	b, err := mgr.ReadFile(ctx, sb.ID, "/workspace/hello.txt")
	if err != nil || string(b) != "local-ok" {
		t.Fatalf("ReadFile failed: %q err=%v", string(b), err)
	}

	entries, err := mgr.ListDir(ctx, sb.ID, "/workspace")
	if err != nil || len(entries) != 1 || entries[0].Name != "hello.txt" {
		t.Fatalf("ListDir unexpected: %+v err=%v", entries, err)
	}

	res, err := mgr.Exec(ctx, sb.ID, sandbox.ExecRequest{Shell: "echo hello-local"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("Exec failed: %+v err=%v", res, err)
	}

	sb2, err := mgr.Create(ctx, sandbox.SandboxConfig{})
	if err != nil {
		t.Fatalf("Create sb2 failed: %v", err)
	}
	defer func() { _ = mgr.Destroy(ctx, sb2.ID) }()
	if err := drv.CloneWorkspace(sb.ID, sb2.ID); err != nil {
		t.Fatalf("CloneWorkspace failed: %v", err)
	}
	cloned, err := mgr.ReadFile(ctx, sb2.ID, "/workspace/hello.txt")
	if err != nil || string(cloned) != "local-ok" {
		t.Fatalf("cloned file mismatch: %q err=%v", string(cloned), err)
	}
}
