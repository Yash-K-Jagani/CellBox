package firecracker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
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

func TestFirecrackerGuestAgentClient(t *testing.T) {
	guestSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/exec":
			_ = json.NewEncoder(w).Encode(map[string]any{"exit_code": 0, "stdout": "vm-ok\n"})
		case "/file/write":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		case "/file/read":
			_ = json.NewEncoder(w).Encode(map[string]string{"content_b64": base64.StdEncoding.EncodeToString([]byte("hi"))})
		default:
			http.NotFound(w, r)
		}
	}))
	defer guestSrv.Close()

	drv := NewDriver(Config{GuestURL: guestSrv.URL})
	sb := &sandbox.Sandbox{ID: "fc-1"}
	ctx := context.Background()

	res, err := drv.Exec(ctx, sb, sandbox.ExecRequest{Shell: "echo vm-ok"})
	if err != nil || res.Stdout != "vm-ok\n" {
		t.Fatalf("guest Exec failed: %+v err=%v", res, err)
	}
	if err := drv.WriteFile(ctx, sb, "/workspace/a.txt", []byte("hi"), 0o644); err != nil {
		t.Fatalf("guest WriteFile failed: %v", err)
	}
	b, err := drv.ReadFile(ctx, sb, "/workspace/a.txt")
	if err != nil || string(b) != "hi" {
		t.Fatalf("guest ReadFile failed: %q err=%v", string(b), err)
	}

	jArgs := drv.BuildJailerArgs("fc-jail-1")
	joined := strings.Join(jArgs, " ")
	if !strings.Contains(joined, "--id fc-jail-1") || !strings.Contains(joined, "--uid 1000") {
		t.Fatalf("unexpected jailer args: %v", jArgs)
	}

	sc := drv.BuildSnapshotCreateBody("fc-1", true)
	if sc.SnapshotType != "Diff" || !strings.Contains(sc.MemFilePath, "mem.snap") {
		t.Fatalf("unexpected snapshot create body: %+v", sc)
	}
	sl := drv.BuildSnapshotLoadBody("fc-1", true)
	if !sl.ResumeVM || !sl.EnableDiffSnapshots {
		t.Fatalf("unexpected snapshot load body: %+v", sl)
	}
	vc := drv.BuildVsockConfig("fc-1", 0)
	if vc.GuestCID != 3 || !strings.Contains(vc.UDSPath, "v.sock") {
		t.Fatalf("unexpected vsock config: %+v", vc)
	}
}
