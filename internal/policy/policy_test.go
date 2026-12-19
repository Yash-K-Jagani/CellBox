package policy

import (
	"errors"
	"testing"
)

func TestPolicyEngine(t *testing.T) {
	p := DefaultPolicy()
	p.ReadOnlyPaths = []string{"/workspace/locked"}
	p.MaxExecsPerSandbox = 2
	p.MaxOutputBytes = 10

	eng, err := NewEngine(p)
	if err != nil {
		t.Fatalf("NewEngine failed: %v", err)
	}

	if err := eng.CheckExec("sb-1", "rm -rf /"); !errors.Is(err, ErrPolicyDenied) {
		t.Fatalf("expected ErrPolicyDenied for rm -rf /, got %v", err)
	}
	if err := eng.CheckExec("sb-1", "echo ok"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := eng.CheckExec("sb-1", "ls -la"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := eng.CheckExec("sb-1", "pwd"); !errors.Is(err, ErrPolicyDenied) {
		t.Fatalf("expected ErrPolicyDenied for budget overflow, got %v", err)
	}

	if err := eng.CheckWrite("/workspace/locked/secret.txt"); !errors.Is(err, ErrPolicyDenied) {
		t.Fatalf("expected ErrPolicyDenied for read-only path, got %v", err)
	}
	if err := eng.CheckWrite("/workspace/main.py"); err != nil {
		t.Fatalf("unexpected write error: %v", err)
	}

	trunc := eng.TruncateOutput("0123456789abcdef")
	if len(trunc) <= 10 || trunc[:10] != "0123456789" {
		t.Fatalf("unexpected truncation: %q", trunc)
	}
}
