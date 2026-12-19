package firecracker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"cellbox/internal/sandbox"
)

var ErrRequiresLinuxKVM = errors.New("firecracker driver requires Linux with /dev/kvm")

// Config configures the Firecracker microVM driver.
type Config struct {
	FirecrackerBin string
	KernelPath     string
	RootfsPath     string
	StateDir       string
}

// VMConfig represents the JSON configuration passed to `firecracker --config-file`.
type VMConfig struct {
	BootSource struct {
		KernelImagePath string `json:"kernel_image_path"`
		BootArgs        string `json:"boot_args"`
	} `json:"boot-source"`
	Drives []struct {
		DriveID      string `json:"drive_id"`
		PathOnHost   string `json:"path_on_host"`
		IsRootDevice bool   `json:"is_root_device"`
		IsReadOnly   bool   `json:"is_read_only"`
	} `json:"drives"`
	MachineConfig struct {
		VCPUCount  int  `json:"vcpu_count"`
		MemSizeMiB int  `json:"mem_size_mib"`
		Smt        bool `json:"smt"`
	} `json:"machine-config"`
}

type vmInstance struct {
	cmd       *exec.Cmd
	dir       string
	socket    string
	configLoc string
}

// Driver implements sandbox.Driver using Firecracker microVMs on Linux KVM.
type Driver struct {
	cfg Config
	mu  sync.RWMutex
	vms map[string]*vmInstance
}

// NewDriver creates a Firecracker Driver.
func NewDriver(cfg Config) *Driver {
	if cfg.FirecrackerBin == "" {
		cfg.FirecrackerBin = "firecracker"
	}
	if cfg.StateDir == "" {
		cfg.StateDir = filepath.Join(os.TempDir(), "cellbox-firecracker")
	}
	return &Driver{
		cfg: cfg,
		vms: make(map[string]*vmInstance),
	}
}

func (d *Driver) Name() string { return "firecracker" }

func (d *Driver) Ping(ctx context.Context) error {
	if runtime.GOOS != "linux" {
		return ErrRequiresLinuxKVM
	}
	if _, err := os.Stat("/dev/kvm"); err != nil {
		return fmt.Errorf("%w: %v", ErrRequiresLinuxKVM, err)
	}
	if _, err := exec.LookPath(d.cfg.FirecrackerBin); err != nil {
		return fmt.Errorf("firecracker binary %q not found: %w", d.cfg.FirecrackerBin, err)
	}
	return nil
}

// BuildVMConfig constructs a Firecracker VMConfig from a SandboxConfig.
func (d *Driver) BuildVMConfig(cfg sandbox.SandboxConfig) VMConfig {
	vcpus := int(cfg.Limits.CPUs)
	if vcpus <= 0 {
		vcpus = 1
	}
	memMiB := int(cfg.Limits.MemoryMB)
	if memMiB <= 0 {
		memMiB = 512
	}
	var vm VMConfig
	vm.BootSource.KernelImagePath = d.cfg.KernelPath
	vm.BootSource.BootArgs = "console=ttyS0 reboot=k panic=1 pci=off"
	vm.Drives = []struct {
		DriveID      string `json:"drive_id"`
		PathOnHost   string `json:"path_on_host"`
		IsRootDevice bool   `json:"is_root_device"`
		IsReadOnly   bool   `json:"is_read_only"`
	}{
		{
			DriveID:      "rootfs",
			PathOnHost:   d.cfg.RootfsPath,
			IsRootDevice: true,
			IsReadOnly:   false,
		},
	}
	vm.MachineConfig.VCPUCount = vcpus
	vm.MachineConfig.MemSizeMiB = memMiB
	vm.MachineConfig.Smt = false
	return vm
}

func (d *Driver) Create(ctx context.Context, cfg sandbox.SandboxConfig) (*sandbox.Sandbox, error) {
	if err := d.Ping(ctx); err != nil {
		return nil, err
	}
	if d.cfg.KernelPath == "" || d.cfg.RootfsPath == "" {
		return nil, fmt.Errorf("firecracker requires KernelPath and RootfsPath")
	}

	vmDir := filepath.Join(d.cfg.StateDir, cfg.ID)
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		return nil, err
	}
	sockPath := filepath.Join(vmDir, "firecracker.sock")
	cfgPath := filepath.Join(vmDir, "vm.json")

	vmCfg := d.BuildVMConfig(cfg)
	data, _ := json.MarshalIndent(vmCfg, "", "  ")
	if err := os.WriteFile(cfgPath, data, 0o600); err != nil {
		return nil, err
	}

	cmd := exec.CommandContext(ctx, d.cfg.FirecrackerBin, "--api-sock", sockPath, "--config-file", cfgPath)
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(vmDir)
		return nil, fmt.Errorf("start firecracker: %w", err)
	}

	d.mu.Lock()
	d.vms[cfg.ID] = &vmInstance{cmd: cmd, dir: vmDir, socket: sockPath, configLoc: cfgPath}
	d.mu.Unlock()

	now := time.Now()
	return &sandbox.Sandbox{
		ID:        cfg.ID,
		DriverID:  sockPath,
		Profile:   cfg.Profile,
		Image:     d.cfg.RootfsPath,
		Status:    sandbox.StatusRunning,
		CreatedAt: now,
		ExpiresAt: now.Add(cfg.TTL),
		Config:    cfg,
	}, nil
}

func (d *Driver) Exec(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest) (*sandbox.ExecResult, error) {
	return nil, fmt.Errorf("firecracker guest agent exec requires vsock guest-agent inside rootfs")
}

func (d *Driver) ExecStream(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest, stdout, stderr io.Writer) (int, error) {
	return -1, fmt.Errorf("firecracker guest agent exec requires vsock guest-agent inside rootfs")
}

func (d *Driver) ReadFile(ctx context.Context, sb *sandbox.Sandbox, path string) ([]byte, error) {
	return nil, fmt.Errorf("firecracker ReadFile requires vsock guest-agent")
}

func (d *Driver) WriteFile(ctx context.Context, sb *sandbox.Sandbox, path string, data []byte, mode uint32) error {
	return fmt.Errorf("firecracker WriteFile requires vsock guest-agent")
}

func (d *Driver) ListDir(ctx context.Context, sb *sandbox.Sandbox, path string) ([]sandbox.FileEntry, error) {
	return nil, fmt.Errorf("firecracker ListDir requires vsock guest-agent")
}

func (d *Driver) ExportTar(ctx context.Context, sb *sandbox.Sandbox, path string) (io.ReadCloser, error) {
	return nil, fmt.Errorf("firecracker ExportTar requires vsock guest-agent")
}

func (d *Driver) ImportTar(ctx context.Context, sb *sandbox.Sandbox, path string, r io.Reader) error {
	return fmt.Errorf("firecracker ImportTar requires vsock guest-agent")
}

func (d *Driver) Destroy(ctx context.Context, sb *sandbox.Sandbox) error {
	d.mu.Lock()
	vm, ok := d.vms[sb.ID]
	if ok {
		delete(d.vms, sb.ID)
	}
	d.mu.Unlock()
	if !ok {
		return nil
	}
	if vm.cmd != nil && vm.cmd.Process != nil {
		_ = vm.cmd.Process.Kill()
		_, _ = vm.cmd.Process.Wait()
	}
	return os.RemoveAll(vm.dir)
}
