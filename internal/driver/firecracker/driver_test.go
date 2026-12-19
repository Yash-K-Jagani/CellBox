package firecracker

import (
	"context"
	"errors"
	"runtime"
	"testing"

	"cellbox/internal/sandbox"
)

func TestFirecrackerBuildVMConfigAndPing(t *testing.T) {
	drv := NewDriver(Config{
		KernelPath: "/var/lib/cellbox/vmlinux",
		RootfsPath: "/var/lib/cellbox/rootfs.ext4",
	})
	if drv.Name() != "firecracker" {
		t.Fatalf("expected firecracker name")
	}

	vmCfg := drv.BuildVMConfig(sandbox.SandboxConfig{
		Limits: sandbox.ResourceLimits{CPUs: 2.0, MemoryMB: 1024},
	})
	if vmCfg.MachineConfig.VCPUCount != 2 || vmCfg.MachineConfig.MemSizeMiB != 1024 {
		t.Fatalf("unexpected machine config: %+v", vmCfg.MachineConfig)
	}
	if vmCfg.BootSource.KernelImagePath != "/var/lib/cellbox/vmlinux" {
		t.Fatalf("unexpected kernel path: %s", vmCfg.BootSource.KernelImagePath)
	}

	if runtime.GOOS != "linux" {
		if err := drv.Ping(context.Background()); !errors.Is(err, ErrRequiresLinuxKVM) {
			t.Fatalf("expected ErrRequiresLinuxKVM on %s, got %v", runtime.GOOS, err)
		}
	}
}
