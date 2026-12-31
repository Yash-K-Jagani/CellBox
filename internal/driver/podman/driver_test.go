package podman

import (
	"strings"
	"testing"

	"cellbox/internal/sandbox"
)

func TestPodmanAndContainerdRunArgs(t *testing.T) {
	pDrv := NewDriver("podman", "")
	if pDrv.Name() != "podman" {
		t.Fatalf("expected podman name, got %s", pDrv.Name())
	}
	cDrv := NewDriver("nerdctl", "")
	if cDrv.Name() != "containerd" {
		t.Fatalf("expected containerd name, got %s", cDrv.Name())
	}

	args := pDrv.buildRunArgs(sandbox.SandboxConfig{
		ID:          "sb-1",
		NetworkMode: "none",
		Limits:      sandbox.ResourceLimits{MemoryMB: 512, CPUs: 1.5, PIDsLimit: 64},
	}, "cellbox-sb-1")
	joined := strings.Join(args, " ")
	for _, want := range []string{"--cap-drop=ALL", "--read-only", "--memory 512m", "--cpus 1.50", "--pids-limit 64", "--network none"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in args %q", want, joined)
		}
	}
}
