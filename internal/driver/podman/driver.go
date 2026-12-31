package podman

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"cellbox/internal/sandbox"
)

// Driver implements sandbox.Driver using rootless Podman or containerd (nerdctl) CLI.
type Driver struct {
	bin          string
	defaultImage string
	mu           sync.RWMutex
	containers   map[string]string
}

// NewDriver creates a Podman or containerd (nerdctl) driver.
func NewDriver(runtimeBin, defaultImage string) *Driver {
	if runtimeBin == "" {
		runtimeBin = "podman"
	}
	if defaultImage == "" {
		defaultImage = "cellbox-base:latest"
	}
	return &Driver{
		bin:          runtimeBin,
		defaultImage: defaultImage,
		containers:   make(map[string]string),
	}
}

func (d *Driver) Name() string {
	if strings.Contains(d.bin, "nerdctl") {
		return "containerd"
	}
	return "podman"
}

func (d *Driver) Ping(ctx context.Context) error {
	return exec.CommandContext(ctx, d.bin, "info").Run()
}

func (d *Driver) buildRunArgs(cfg sandbox.SandboxConfig, name string) []string {
	img := cfg.Image
	if img == "" {
		img = d.defaultImage
	}
	args := []string{
		"run", "-d", "--name", name,
		"--cap-drop=ALL",
		"--security-opt", "no-new-privileges:true",
		"-w", sandbox.DefaultWorkspaceDir,
	}
	if cfg.ReadOnlyRootfs == nil || *cfg.ReadOnlyRootfs {
		args = append(args, "--read-only", "--tmpfs", "/tmp:rw,nosuid,size=256m")
	}
	if cfg.Limits.MemoryMB > 0 {
		args = append(args, "--memory", strconv.FormatInt(cfg.Limits.MemoryMB, 10)+"m")
	}
	if cfg.Limits.CPUs > 0 {
		args = append(args, "--cpus", fmt.Sprintf("%.2f", cfg.Limits.CPUs))
	}
	if cfg.Limits.PIDsLimit > 0 {
		args = append(args, "--pids-limit", strconv.FormatInt(cfg.Limits.PIDsLimit, 10))
	}
	if cfg.NetworkMode != "" && cfg.NetworkMode != sandbox.NetworkAllowlist {
		args = append(args, "--network", cfg.NetworkMode)
	}
	if cfg.WorkspaceHostPath != "" {
		abs, _ := filepath.Abs(cfg.WorkspaceHostPath)
		args = append(args, "-v", abs+":"+sandbox.DefaultWorkspaceDir)
	}
	for k, v := range cfg.Env {
		args = append(args, "-e", k+"="+v)
	}
	args = append(args, img, "sleep", "infinity")
	return args
}

func (d *Driver) Create(ctx context.Context, cfg sandbox.SandboxConfig) (*sandbox.Sandbox, error) {
	name := "cellbox-" + cfg.ID
	args := d.buildRunArgs(cfg, name)
	out, err := exec.CommandContext(ctx, d.bin, args...).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s run failed: %w (%s)", d.bin, err, strings.TrimSpace(string(out)))
	}
	cid := strings.TrimSpace(string(out))
	d.mu.Lock()
	d.containers[cfg.ID] = cid
	d.mu.Unlock()
	now := time.Now()
	img := cfg.Image
	if img == "" {
		img = d.defaultImage
	}
	return &sandbox.Sandbox{
		ID:        cfg.ID,
		DriverID:  cid,
		Profile:   cfg.Profile,
		Image:     img,
		Status:    sandbox.StatusRunning,
		CreatedAt: now,
		ExpiresAt: now.Add(cfg.TTL),
		Config:    cfg,
	}, nil
}

func (d *Driver) Exec(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest) (*sandbox.ExecResult, error) {
	var stdout, stderr bytes.Buffer
	start := time.Now()
	code, err := d.ExecStream(ctx, sb, req, &stdout, &stderr)
	if err != nil {
		return nil, err
	}
	return &sandbox.ExecResult{
		ExitCode: code,
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		Duration: time.Since(start),
	}, nil
}

func (d *Driver) ExecStream(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest, stdout, stderr io.Writer) (int, error) {
	if req.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}
	args := []string{"exec"}
	if req.WorkDir != "" {
		args = append(args, "-w", req.WorkDir)
	}
	for k, v := range req.Env {
		args = append(args, "-e", k+"="+v)
	}
	args = append(args, sb.DriverID)
	if len(req.Cmd) > 0 {
		args = append(args, req.Cmd...)
	} else {
		args = append(args, "/bin/sh", "-c", req.Shell)
	}
	cmd := exec.CommandContext(ctx, d.bin, args...)
	if req.Stdin != "" {
		cmd.Stdin = strings.NewReader(req.Stdin)
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), nil
		}
		return 1, err
	}
	return 0, nil
}

func (d *Driver) ReadFile(ctx context.Context, sb *sandbox.Sandbox, path string) ([]byte, error) {
	cleaned, err := sandbox.CleanContainerPath(path)
	if err != nil {
		return nil, err
	}
	res, err := d.Exec(ctx, sb, sandbox.ExecRequest{Cmd: []string{"cat", cleaned}})
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("read %s failed: %s", cleaned, res.Stderr)
	}
	return []byte(res.Stdout), nil
}

func (d *Driver) WriteFile(ctx context.Context, sb *sandbox.Sandbox, path string, data []byte, mode uint32) error {
	cleaned, err := sandbox.CleanContainerPath(path)
	if err != nil {
		return err
	}
	res, err := d.Exec(ctx, sb, sandbox.ExecRequest{
		Cmd:   []string{"/bin/sh", "-c", fmt.Sprintf("mkdir -p %q && cat > %q", filepath.ToSlash(filepath.Dir(cleaned)), cleaned)},
		Stdin: string(data),
	})
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("write %s failed: %s", cleaned, res.Stderr)
	}
	return nil
}

func (d *Driver) ListDir(ctx context.Context, sb *sandbox.Sandbox, path string) ([]sandbox.FileEntry, error) {
	cleaned, err := sandbox.CleanContainerPath(path)
	if err != nil {
		return nil, err
	}
	res, err := d.Exec(ctx, sb, sandbox.ExecRequest{Cmd: []string{"ls", "-1", cleaned}})
	if err != nil || res.ExitCode != 0 {
		return nil, fmt.Errorf("list %s failed", cleaned)
	}
	var out []sandbox.FileEntry
	for _, line := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
		if line != "" {
			out = append(out, sandbox.FileEntry{Name: line, Path: filepath.ToSlash(filepath.Join(cleaned, line))})
		}
	}
	return out, nil
}

func (d *Driver) ExportTar(ctx context.Context, sb *sandbox.Sandbox, path string) (io.ReadCloser, error) {
	cleaned, err := sandbox.CleanContainerPath(path)
	if err != nil {
		return nil, err
	}
	out, err := exec.CommandContext(ctx, d.bin, "exec", sb.DriverID, "tar", "-cf", "-", "-C", filepath.ToSlash(filepath.Dir(cleaned)), filepath.Base(cleaned)).Output()
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(out)), nil
}

func (d *Driver) ImportTar(ctx context.Context, sb *sandbox.Sandbox, path string, r io.Reader) error {
	cleaned, err := sandbox.CleanContainerPath(path)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, d.bin, "exec", "-i", sb.DriverID, "tar", "-xf", "-", "-C", cleaned)
	cmd.Stdin = r
	return cmd.Run()
}

func (d *Driver) Destroy(ctx context.Context, sb *sandbox.Sandbox) error {
	d.mu.Lock()
	delete(d.containers, sb.ID)
	d.mu.Unlock()
	return exec.CommandContext(ctx, d.bin, "rm", "-f", sb.DriverID).Run()
}
