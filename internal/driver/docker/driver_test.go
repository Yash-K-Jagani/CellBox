package docker

import (
	"testing"

	"cellbox/internal/sandbox"
)

func TestBuildHostConfigGPUPassthrough(t *testing.T) {
	hc, err := buildHostConfig(sandbox.SandboxConfig{
		GPUs:   2,
		Limits: sandbox.DefaultLimits(),
	}, true)
	if err != nil {
		t.Fatalf("buildHostConfig failed: %v", err)
	}
	if len(hc.DeviceRequests) != 1 || hc.DeviceRequests[0].Count != 2 {
		t.Fatalf("expected 1 device request with Count=2, got %+v", hc.DeviceRequests)
	}
	if len(hc.DeviceRequests[0].Capabilities) == 0 || hc.DeviceRequests[0].Capabilities[0][0] != "gpu" {
		t.Fatalf("expected gpu capability, got %+v", hc.DeviceRequests[0].Capabilities)
	}

	hcProfile, err := buildHostConfig(sandbox.SandboxConfig{
		Profile: sandbox.ProfileGPU,
		Limits:  sandbox.DefaultLimits(),
	}, false)
	if err != nil {
		t.Fatalf("buildHostConfig profile gpu failed: %v", err)
	}
	if len(hcProfile.DeviceRequests) != 1 || hcProfile.DeviceRequests[0].Count != 1 {
		t.Fatalf("expected default Count=1 for ProfileGPU, got %+v", hcProfile.DeviceRequests)
	}
}
