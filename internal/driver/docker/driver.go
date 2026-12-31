package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"cellbox/internal/sandbox"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

const (
	DefaultImage = "cellbox-base:latest"
	LabelManaged = "cellbox.managed"
	LabelID      = "cellbox.id"
	LabelProfile = "cellbox.profile"
)

// Driver implements sandbox.Driver using the local Docker/Moby daemon.
type Driver struct {
	cli          *client.Client
	defaultImage string
}

// NewDriver creates a Docker driver using standard DOCKER_* environment settings.
func NewDriver(defaultImage string) (*Driver, error) {
	cli, err := client.New(client.FromEnv)
	if err != nil {
		return nil, fmt.Errorf("init docker client: %w", err)
	}
	if defaultImage == "" {
		defaultImage = DefaultImage
	}
	return &Driver{
		cli:          cli,
		defaultImage: defaultImage,
	}, nil
}

// Close closes the underlying Docker client.
func (d *Driver) Close() error {
	return d.cli.Close()
}

func (d *Driver) Name() string {
	return "docker"
}

func (d *Driver) Ping(ctx context.Context) error {
	_, err := d.cli.Ping(ctx, client.PingOptions{})
	return err
}

func (d *Driver) resolveImage(cfg sandbox.SandboxConfig) string {
	if cfg.Image != "" {
		return cfg.Image
	}
	return d.defaultImage
}

func (d *Driver) Create(ctx context.Context, cfg sandbox.SandboxConfig) (*sandbox.Sandbox, error) {
	image := d.resolveImage(cfg)

	envList := make([]string, 0, len(cfg.Env)+4)
	for k, v := range cfg.Env {
		envList = append(envList, k+"="+v)
	}
	if cfg.ProxyURL != "" {
		envList = append(envList,
			"HTTP_PROXY="+cfg.ProxyURL,
			"HTTPS_PROXY="+cfg.ProxyURL,
			"http_proxy="+cfg.ProxyURL,
			"https_proxy="+cfg.ProxyURL,
		)
	}

	roRoot := true
	if cfg.ReadOnlyRootfs != nil {
		roRoot = *cfg.ReadOnlyRootfs
	}

	hostCfg, err := buildHostConfig(cfg, roRoot)
	if err != nil {
		return nil, err
	}

	containerCfg := &container.Config{
		Image:        image,
		Cmd:          []string{"sleep", "infinity"},
		WorkingDir:   sandbox.DefaultWorkspaceDir,
		Env:          envList,
		Tty:          false,
		AttachStdin:  false,
		AttachStdout: false,
		AttachStderr: false,
		Labels: map[string]string{
			LabelManaged: "true",
			LabelID:      cfg.ID,
			LabelProfile: cfg.Profile,
		},
	}

	resp, err := d.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config:     containerCfg,
		HostConfig: hostCfg,
		Name:       "cellbox-" + cfg.ID,
	})
	if err != nil {
		return nil, fmt.Errorf("docker create: %w", err)
	}

	if _, err := d.cli.ContainerStart(ctx, resp.ID, client.ContainerStartOptions{}); err != nil {
		_, _ = d.cli.ContainerRemove(context.Background(), resp.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
		return nil, fmt.Errorf("docker start: %w", err)
	}

	now := time.Now()
	return &sandbox.Sandbox{
		ID:        cfg.ID,
		DriverID:  resp.ID,
		Profile:   cfg.Profile,
		Image:     image,
		Status:    sandbox.StatusRunning,
		CreatedAt: now,
		ExpiresAt: now.Add(cfg.TTL),
		Config:    cfg,
	}, nil
}

func buildExecCmd(req sandbox.ExecRequest) []string {
	if len(req.Cmd) > 0 {
		return req.Cmd
	}
	return []string{"/bin/sh", "-c", req.Shell}
}

func buildExecEnv(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

func (d *Driver) Exec(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest) (*sandbox.ExecResult, error) {
	var stdoutBuf, stderrBuf bytes.Buffer
	start := time.Now()

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = sandbox.DefaultExecTimeout
	}
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	code, err := d.ExecStream(execCtx, sb, req, &stdoutBuf, &stderrBuf)
	dur := time.Since(start)
	timedOut := execCtx.Err() == context.DeadlineExceeded

	res := &sandbox.ExecResult{
		ExitCode: code,
		Stdout:   stdoutBuf.String(),
		Stderr:   stderrBuf.String(),
		Duration: dur,
		TimedOut: timedOut,
	}
	if err != nil && !timedOut {
		return res, err
	}
	return res, nil
}

func (d *Driver) ExecStream(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest, stdout, stderr io.Writer) (int, error) {
	cmd := buildExecCmd(req)
	attachStdin := req.Stdin != ""

	execCreate, err := d.cli.ExecCreate(ctx, sb.DriverID, client.ExecCreateOptions{
		Cmd:          cmd,
		WorkingDir:   req.WorkDir,
		Env:          buildExecEnv(req.Env),
		AttachStdin:  attachStdin,
		AttachStdout: true,
		AttachStderr: true,
		TTY:          false,
	})
	if err != nil {
		return -1, fmt.Errorf("docker exec create: %w", err)
	}

	attach, err := d.cli.ExecAttach(ctx, execCreate.ID, client.ExecAttachOptions{TTY: false})
	if err != nil {
		return -1, fmt.Errorf("docker exec attach: %w", err)
	}
	defer attach.Close()

	if attachStdin {
		go func() {
			_, _ = io.WriteString(attach.Conn, req.Stdin)
			_ = attach.CloseWrite()
		}()
	}

	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	copyDone := make(chan error, 1)
	go func() {
		_, copyErr := stdcopy.StdCopy(stdout, stderr, attach.Reader)
		copyDone <- copyErr
	}()

	select {
	case <-ctx.Done():
		return -1, ctx.Err()
	case copyErr := <-copyDone:
		if copyErr != nil {
			return -1, fmt.Errorf("docker exec stream: %w", copyErr)
		}
	}

	inspect, err := d.cli.ExecInspect(ctx, execCreate.ID, client.ExecInspectOptions{})
	if err != nil {
		return -1, fmt.Errorf("docker exec inspect: %w", err)
	}
	return inspect.ExitCode, nil
}

func (d *Driver) ReadFile(ctx context.Context, sb *sandbox.Sandbox, filePath string) ([]byte, error) {
	res, err := d.cli.CopyFromContainer(ctx, sb.DriverID, client.CopyFromContainerOptions{
		SourcePath: filePath,
	})
	if err != nil {
		return nil, fmt.Errorf("copy from container %s: %w", filePath, err)
	}
	defer res.Content.Close()

	tr := tar.NewReader(res.Content)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar header: %w", err)
		}
		if hdr.Typeflag == tar.TypeReg || hdr.Typeflag == tar.TypeRegA {
			return io.ReadAll(tr)
		}
	}
	return nil, fmt.Errorf("file not found in archive: %s", filePath)
}

func (d *Driver) WriteFile(ctx context.Context, sb *sandbox.Sandbox, filePath string, data []byte, mode uint32) error {
	dir := path.Dir(filePath)
	base := path.Base(filePath)

	if dir != "/" && dir != "." && dir != sandbox.DefaultWorkspaceDir && dir != "/tmp" {
		if _, err := d.Exec(ctx, sb, sandbox.ExecRequest{
			Cmd:     []string{"mkdir", "-p", dir},
			WorkDir: "/",
		}); err != nil {
			return fmt.Errorf("ensure parent dir %s: %w", dir, err)
		}
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	hdr := &tar.Header{
		Name:    base,
		Mode:    int64(mode),
		Size:    int64(len(data)),
		ModTime: time.Now(),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("write tar header: %w", err)
	}
	if _, err := tw.Write(data); err != nil {
		return fmt.Errorf("write tar body: %w", err)
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("close tar writer: %w", err)
	}

	return d.extractTarViaExec(ctx, sb, dir, &buf)
}

func (d *Driver) ListDir(ctx context.Context, sb *sandbox.Sandbox, dirPath string) ([]sandbox.FileEntry, error) {
	script := `for f in "$1"/* "$1"/.[!.]* "$1"/..?*; do [ -e "$f" ] || continue; stat -c '%n|%F|%s|%a|%Y' "$f"; done`
	res, err := d.Exec(ctx, sb, sandbox.ExecRequest{
		Cmd:     []string{"/bin/sh", "-c", script, "--", dirPath},
		WorkDir: "/",
	})
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("list dir failed (exit %d): %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}

	lines := strings.Split(strings.TrimSpace(res.Stdout), "\n")
	entries := make([]sandbox.FileEntry, 0, len(lines))
	for _, line := range lines {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 5)
		if len(parts) != 5 {
			continue
		}
		size, _ := strconv.ParseInt(parts[2], 10, 64)
		unixSec, _ := strconv.ParseInt(parts[4], 10, 64)
		entries = append(entries, sandbox.FileEntry{
			Name:    path.Base(parts[0]),
			Path:    parts[0],
			IsDir:   strings.Contains(parts[1], "directory"),
			Size:    size,
			Mode:    parts[3],
			ModTime: time.Unix(unixSec, 0),
		})
	}
	return entries, nil
}

func (d *Driver) ExportTar(ctx context.Context, sb *sandbox.Sandbox, srcPath string) (io.ReadCloser, error) {
	res, err := d.cli.CopyFromContainer(ctx, sb.DriverID, client.CopyFromContainerOptions{
		SourcePath: srcPath,
	})
	if err != nil {
		return nil, fmt.Errorf("export tar %s: %w", srcPath, err)
	}
	return res.Content, nil
}

func (d *Driver) ImportTar(ctx context.Context, sb *sandbox.Sandbox, dstPath string, r io.Reader) error {
	return d.extractTarViaExec(ctx, sb, dstPath, r)
}

func (d *Driver) extractTarViaExec(ctx context.Context, sb *sandbox.Sandbox, dstPath string, r io.Reader) error {
	execCreate, err := d.cli.ExecCreate(ctx, sb.DriverID, client.ExecCreateOptions{
		Cmd:          []string{"tar", "-xf", "-", "-C", dstPath},
		WorkingDir:   "/",
		AttachStdin:  true,
		AttachStdout: true,
		AttachStderr: true,
		TTY:          false,
	})
	if err != nil {
		return fmt.Errorf("docker exec create for tar: %w", err)
	}

	attach, err := d.cli.ExecAttach(ctx, execCreate.ID, client.ExecAttachOptions{TTY: false})
	if err != nil {
		return fmt.Errorf("docker exec attach for tar: %w", err)
	}
	defer attach.Close()

	stdinErrCh := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(attach.Conn, r)
		_ = attach.CloseWrite()
		stdinErrCh <- copyErr
	}()

	var stderrBuf bytes.Buffer
	_, outErr := stdcopy.StdCopy(io.Discard, &stderrBuf, attach.Reader)
	if stdinErr := <-stdinErrCh; stdinErr != nil {
		return fmt.Errorf("stream tar stdin: %w", stdinErr)
	}
	if outErr != nil {
		return fmt.Errorf("read tar exec output: %w", outErr)
	}

	inspect, err := d.cli.ExecInspect(ctx, execCreate.ID, client.ExecInspectOptions{})
	if err != nil {
		return fmt.Errorf("inspect tar exec: %w", err)
	}
	if inspect.ExitCode != 0 {
		return fmt.Errorf("tar extract failed (exit %d): %s", inspect.ExitCode, strings.TrimSpace(stderrBuf.String()))
	}
	return nil
}

func (d *Driver) Destroy(ctx context.Context, sb *sandbox.Sandbox) error {
	_, err := d.cli.ContainerRemove(ctx, sb.DriverID, client.ContainerRemoveOptions{
		Force:         true,
		RemoveVolumes: true,
	})
	return err
}

func buildHostConfig(cfg sandbox.SandboxConfig, roRoot bool) (*container.HostConfig, error) {
	pidsLimit := cfg.Limits.PIDsLimit
	hostCfg := &container.HostConfig{
		NetworkMode:    container.NetworkMode(cfg.NetworkMode),
		Runtime:        cfg.Runtime,
		CapDrop:        []string{"ALL"},
		SecurityOpt:    []string{"no-new-privileges:true"},
		ReadonlyRootfs: roRoot,
		Tmpfs: map[string]string{
			"/tmp": "rw,nosuid,size=256m",
		},
		Resources: container.Resources{
			Memory:    cfg.Limits.MemoryMB * 1024 * 1024,
			NanoCPUs:  int64(cfg.Limits.CPUs * 1e9),
			PidsLimit: &pidsLimit,
		},
	}

	if len(cfg.GPUDeviceIDs) > 0 {
		hostCfg.DeviceRequests = []container.DeviceRequest{
			{
				Driver:       "nvidia",
				DeviceIDs:    append([]string(nil), cfg.GPUDeviceIDs...),
				Capabilities: [][]string{{"gpu"}},
			},
		}
	} else if cfg.GPUs > 0 || cfg.Profile == sandbox.ProfileGPU {
		gpuCount := cfg.GPUs
		if gpuCount <= 0 {
			gpuCount = 1
		}
		hostCfg.DeviceRequests = []container.DeviceRequest{
			{
				Driver:       "nvidia",
				Count:        gpuCount,
				Capabilities: [][]string{{"gpu"}},
			},
		}
	}

	if cfg.WorkspaceHostPath != "" {
		absHost, err := filepath.Abs(cfg.WorkspaceHostPath)
		if err != nil {
			return nil, fmt.Errorf("resolve workspace host path: %w", err)
		}
		hostCfg.Mounts = []mount.Mount{
			{
				Type:     mount.TypeBind,
				Source:   absHost,
				Target:   sandbox.DefaultWorkspaceDir,
				ReadOnly: cfg.VolumeReadOnly,
			},
		}
	} else if roRoot {
		hostCfg.Tmpfs[sandbox.DefaultWorkspaceDir] = "rw,nosuid,size=512m,uid=100,gid=101"
	}

	// If allowlist proxy is on host, container needs bridge or custom network to reach host.docker.internal.
	if cfg.NetworkMode == sandbox.NetworkAllowlist {
		hostCfg.NetworkMode = container.NetworkMode(sandbox.NetworkBridge)
		hostCfg.ExtraHosts = []string{"host.docker.internal:host-gateway"}
	}

	return hostCfg, nil
}
