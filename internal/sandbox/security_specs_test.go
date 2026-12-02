package sandbox

import (
	"context"
	"errors"
	"testing"
)

func TestCleanPaths(t *testing.T) {
	p, err := CleanContainerPath("hello.py")
	if err != nil || p != "/workspace/hello.py" {
		t.Fatalf("expected /workspace/hello.py, got %q err=%v", p, err)
	}

	if _, err := CleanContainerPath("bad\x00path"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("expected ErrUnsafePath for null byte, got %v", err)
	}

	if _, err := CleanWorkspacePath("/etc/passwd"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("expected ErrUnsafePath for /etc/passwd, got %v", err)
	}

	if _, err := CleanWorkspacePath("../../etc/passwd"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("expected ErrUnsafePath for traversal, got %v", err)
	}

	wp, err := CleanWorkspacePath("src/../main.py")
	if err != nil || wp != "/workspace/main.py" {
		t.Fatalf("expected /workspace/main.py, got %q err=%v", wp, err)
	}
}

func TestSpecsAndMaxSandboxes(t *testing.T) {
	specs := ListSpecs()
	if len(specs) < 4 {
		t.Fatalf("expected at least 4 built-in specs, got %d", len(specs))
	}

	cfg := NormalizeConfig(SandboxConfig{Spec: "strict-interpreter"})
	if cfg.Limits.MemoryMB != 256 || cfg.Limits.PIDsLimit != 64 {
		t.Fatalf("expected strict-interpreter limits, got %+v", cfg.Limits)
	}

	ctx := context.Background()
	drv := newMockDriver()
	mgr := NewManager(drv)
	mgr.SetMaxSandboxes(1)

	if _, err := mgr.Create(ctx, SandboxConfig{}); err != nil {
		t.Fatalf("first create failed: %v", err)
	}
	if _, err := mgr.Create(ctx, SandboxConfig{}); !errors.Is(err, ErrMaxSandboxesReached) {
		t.Fatalf("expected ErrMaxSandboxesReached, got %v", err)
	}

	if err := mgr.WriteFiles(ctx, mgr.List()[0].ID, map[string][]byte{
		"a.py": []byte("print(1)"),
		"b.py": []byte("print(2)"),
	}); err != nil {
		t.Fatalf("WriteFiles failed: %v", err)
	}
}
