package k8s

import (
	"testing"

	"cellbox/internal/sandbox"
)

func TestBuildPodManifest(t *testing.T) {
	drv := NewDriver("cellbox-ns", "")
	if drv.Name() != "k8s" {
		t.Fatalf("expected k8s name, got %s", drv.Name())
	}
	m := drv.BuildPodManifest(sandbox.SandboxConfig{
		ID:     "sb-k8s-1",
		Limits: sandbox.ResourceLimits{MemoryMB: 1024, CPUs: 2.0},
	}, "cellbox-sb-k8s-1")

	spec := m["spec"].(map[string]any)
	if spec["automountServiceAccountToken"] != false {
		t.Fatalf("expected automountServiceAccountToken=false")
	}
	containers := spec["containers"].([]map[string]any)
	sec := containers[0]["securityContext"].(map[string]any)
	if sec["allowPrivilegeEscalation"] != false || sec["readOnlyRootFilesystem"] != true {
		t.Fatalf("unexpected securityContext: %+v", sec)
	}
}
