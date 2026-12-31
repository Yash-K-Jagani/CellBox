package firecracker

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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
	GuestURL       string // Optional cellbox-guest HTTP endpoint (e.g. http://127.0.0.1:19900)
	JailerBin      string // Optional Firecracker jailer binary path
	JailerUID      int
	JailerGID      int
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
	if d.cfg.GuestURL == "" {
		return nil, fmt.Errorf("firecracker guest agent exec requires GuestURL (cellbox-guest)")
	}
	payload, _ := json.Marshal(map[string]any{
		"cmd":         req.Cmd,
		"shell":       req.Shell,
		"work_dir":    req.WorkDir,
		"timeout_sec": req.Timeout.Seconds(),
	})
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, d.cfg.GuestURL+"/exec", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("guest exec: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("guest exec status %d: %s", resp.StatusCode, string(b))
	}
	var out struct {
		ExitCode   int    `json:"exit_code"`
		Stdout     string `json:"stdout"`
		Stderr     string `json:"stderr"`
		DurationMS int64  `json:"duration_ms"`
		TimedOut   bool   `json:"timed_out"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &sandbox.ExecResult{
		ExitCode: out.ExitCode,
		Stdout:   out.Stdout,
		Stderr:   out.Stderr,
		Duration: time.Duration(out.DurationMS) * time.Millisecond,
		TimedOut: out.TimedOut,
	}, nil
}

func (d *Driver) ExecStream(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest, stdout, stderr io.Writer) (int, error) {
	res, err := d.Exec(ctx, sb, req)
	if err != nil {
		return -1, err
	}
	if stdout != nil && res.Stdout != "" {
		_, _ = io.WriteString(stdout, res.Stdout)
	}
	if stderr != nil && res.Stderr != "" {
		_, _ = io.WriteString(stderr, res.Stderr)
	}
	return res.ExitCode, nil
}

func (d *Driver) ReadFile(ctx context.Context, sb *sandbox.Sandbox, path string) ([]byte, error) {
	if d.cfg.GuestURL == "" {
		return nil, fmt.Errorf("firecracker ReadFile requires GuestURL (cellbox-guest)")
	}
	payload, _ := json.Marshal(map[string]string{"path": path})
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, d.cfg.GuestURL+"/file/read", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("guest read failed: status %d", resp.StatusCode)
	}
	var out struct {
		ContentB64 string `json:"content_b64"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(out.ContentB64)
}

func (d *Driver) WriteFile(ctx context.Context, sb *sandbox.Sandbox, path string, data []byte, mode uint32) error {
	if d.cfg.GuestURL == "" {
		return fmt.Errorf("firecracker WriteFile requires GuestURL (cellbox-guest)")
	}
	payload, _ := json.Marshal(map[string]any{
		"path":        path,
		"content_b64": base64.StdEncoding.EncodeToString(data),
		"mode":        mode,
	})
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, d.cfg.GuestURL+"/file/write", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("guest write failed: status %d", resp.StatusCode)
	}
	return nil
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

// BuildJailerArgs constructs Firecracker jailer isolation arguments for production Linux KVM sandboxes.
func (d *Driver) BuildJailerArgs(sbID string) []string {
	uid := d.cfg.JailerUID
	if uid <= 0 {
		uid = 1000
	}
	gid := d.cfg.JailerGID
	if gid <= 0 {
		gid = 1000
	}
	fcBin := d.cfg.FirecrackerBin
	if fcBin == "" {
		fcBin = "/usr/local/bin/firecracker"
	}
	return []string{
		"--id", sbID,
		"--exec-file", fcBin,
		"--uid", fmt.Sprintf("%d", uid),
		"--gid", fmt.Sprintf("%d", gid),
		"--chroot-base-dir", d.cfg.StateDir,
	}
}

// SnapshotCreateRequest describes the Firecracker PUT /snapshot/create payload.
type SnapshotCreateRequest struct {
	SnapshotType string `json:"snapshot_type"` // Full or Diff
	SnapshotPath string `json:"snapshot_path"`
	MemFilePath  string `json:"mem_file_path"`
}

// SnapshotLoadRequest describes the Firecracker PUT /snapshot/load payload.
type SnapshotLoadRequest struct {
	SnapshotPath        string `json:"snapshot_path"`
	MemFilePath         string `json:"mem_file_path"`
	EnableDiffSnapshots bool   `json:"enable_diff_snapshots"`
	ResumeVM            bool   `json:"resume_vm"`
}

// VsockConfig describes the Firecracker vsock device attached to a microVM.
type VsockConfig struct {
	GuestCID uint32 `json:"guest_cid"`
	UDSPath  string `json:"uds_path"`
}

// BuildSnapshotCreateBody builds a full or diff Firecracker snapshot request body.
func (d *Driver) BuildSnapshotCreateBody(sbID string, diff bool) SnapshotCreateRequest {
	snapType := "Full"
	if diff {
		snapType = "Diff"
	}
	base := filepath.Join(d.cfg.StateDir, sbID)
	return SnapshotCreateRequest{
		SnapshotType: snapType,
		SnapshotPath: filepath.Join(base, "vmstate.snap"),
		MemFilePath:  filepath.Join(base, "mem.snap"),
	}
}

// BuildSnapshotLoadBody builds a Firecracker snapshot load request for instant resume.
func (d *Driver) BuildSnapshotLoadBody(sbID string, resume bool) SnapshotLoadRequest {
	base := filepath.Join(d.cfg.StateDir, sbID)
	return SnapshotLoadRequest{
		SnapshotPath:        filepath.Join(base, "vmstate.snap"),
		MemFilePath:         filepath.Join(base, "mem.snap"),
		EnableDiffSnapshots: true,
		ResumeVM:            resume,
	}
}

// BuildVsockConfig constructs a deterministic AF_VSOCK configuration for the microVM.
func (d *Driver) BuildVsockConfig(sbID string, guestCID uint32) VsockConfig {
	if guestCID < 3 {
		guestCID = 3
	}
	return VsockConfig{
		GuestCID: guestCID,
		UDSPath:  filepath.Join(d.cfg.StateDir, sbID, "v.sock"),
	}
}
