package sandbox

import (
	"errors"
	"testing"

	"cellbox/internal/policy"
)

func TestSecurityEscapePrevention(t *testing.T) {
	badPaths := []string{
		"/etc/passwd",
		"/workspace/../../etc/shadow",
		"/workspace/../secret",
		"/workspace/foo\x00bar",
	}
	for _, p := range badPaths {
		if _, err := CleanWorkspacePath(p); err == nil {
			t.Fatalf("expected workspace path escape %q to be rejected", p)
		}
	}
	if _, err := CleanContainerPath("/workspace/foo\x00bar"); err == nil {
		t.Fatalf("expected null byte path to be rejected")
	}

	eng, err := policy.NewEngine(policy.DefaultPolicy())
	if err != nil {
		t.Fatalf("NewEngine failed: %v", err)
	}
	badCmds := []string{
		"rm -rf /",
		"rm -rf /*",
		"mkfs.ext4 /dev/sda",
		"dd if=/dev/zero of=/dev/sda",
		":(){ :|:& };:",
	}
	for _, cmd := range badCmds {
		if err := eng.CheckExec("sec-sb", cmd); !errors.Is(err, policy.ErrPolicyDenied) {
			t.Fatalf("expected dangerous command %q to be denied, got %v", cmd, err)
		}
	}
}
