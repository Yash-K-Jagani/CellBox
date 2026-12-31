package local

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"cellbox/internal/sandbox"
)

// Driver implements sandbox.Driver using isolated host temp directories and OS processes (zero-Docker mode).
type Driver struct {
	mu   sync.RWMutex
	dirs map[string]string // sandboxID -> host temp dir
}

// NewDriver creates a local zero-Docker Driver.
func NewDriver() *Driver {
	return &Driver{
		dirs: make(map[string]string),
	}
}

func (d *Driver) Name() string { return "local" }

func (d *Driver) Ping(ctx context.Context) error { return nil }

func (d *Driver) Create(ctx context.Context, cfg sandbox.SandboxConfig) (*sandbox.Sandbox, error) {
	dir := cfg.WorkspaceHostPath
	if dir == "" {
		var err error
		dir, err = os.MkdirTemp("", "cellbox-local-"+cfg.ID+"-")
		if err != nil {
			return nil, fmt.Errorf("create local workspace: %w", err)
		}
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	d.mu.Lock()
	d.dirs[cfg.ID] = dir
	d.mu.Unlock()

	now := time.Now()
	return &sandbox.Sandbox{
		ID:        cfg.ID,
		DriverID:  dir,
		Profile:   cfg.Profile,
		Image:     "local-host",
		Status:    sandbox.StatusRunning,
		CreatedAt: now,
		ExpiresAt: now.Add(cfg.TTL),
		Config:    cfg,
	}, nil
}

func (d *Driver) resolvePath(sb *sandbox.Sandbox, containerPath string) (string, error) {
	d.mu.RLock()
	root := d.dirs[sb.ID]
	d.mu.RUnlock()
	if root == "" {
		return "", fmt.Errorf("%w: %s", sandbox.ErrSandboxNotFound, sb.ID)
	}

	cleaned, err := sandbox.CleanContainerPath(containerPath)
	if err != nil {
		return "", err
	}
	rel := strings.TrimPrefix(cleaned, sandbox.DefaultWorkspaceDir)
	rel = strings.TrimPrefix(rel, "/")
	target := filepath.Join(root, filepath.FromSlash(rel))
	absTarget, _ := filepath.Abs(target)
	if absTarget != root && !strings.HasPrefix(absTarget, root+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: escapes local workspace", sandbox.ErrUnsafePath)
	}
	return absTarget, nil
}

var bufPool = sync.Pool{
	New: func() any { return new(bytes.Buffer) },
}

func (d *Driver) Exec(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest) (*sandbox.ExecResult, error) {
	outBuf := bufPool.Get().(*bytes.Buffer)
	errBuf := bufPool.Get().(*bytes.Buffer)
	outBuf.Reset()
	errBuf.Reset()
	defer func() {
		if outBuf.Cap() <= 64*1024 {
			bufPool.Put(outBuf)
		}
		if errBuf.Cap() <= 64*1024 {
			bufPool.Put(errBuf)
		}
	}()

	start := time.Now()
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = sandbox.DefaultExecTimeout
	}
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	code, err := d.ExecStream(execCtx, sb, req, outBuf, errBuf)
	dur := time.Since(start)
	timedOut := execCtx.Err() == context.DeadlineExceeded
	res := &sandbox.ExecResult{
		ExitCode: code,
		Stdout:   outBuf.String(),
		Stderr:   errBuf.String(),
		Duration: dur,
		TimedOut: timedOut,
	}
	if err != nil && !timedOut {
		return res, err
	}
	return res, nil
}

func (d *Driver) ExecStream(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest, stdout, stderr io.Writer) (int, error) {
	d.mu.RLock()
	root := d.dirs[sb.ID]
	d.mu.RUnlock()
	if root == "" {
		return -1, fmt.Errorf("%w: %s", sandbox.ErrSandboxNotFound, sb.ID)
	}

	var cmd *exec.Cmd
	if len(req.Cmd) > 0 {
		args := make([]string, len(req.Cmd)-1)
		for i, a := range req.Cmd[1:] {
			if strings.HasPrefix(a, "/workspace/") || strings.HasPrefix(a, "/tmp/") {
				if resolved, rErr := d.resolvePath(sb, a); rErr == nil {
					a = resolved
				}
			}
			args[i] = a
		}
		cmd = exec.CommandContext(ctx, req.Cmd[0], args...)
	} else {
		if os.PathSeparator == '\\' {
			cmd = exec.CommandContext(ctx, "cmd", "/C", req.Shell)
		} else {
			cmd = exec.CommandContext(ctx, "/bin/sh", "-c", req.Shell)
		}
	}
	cmd.Dir = root
	if req.Stdin != "" {
		cmd.Stdin = strings.NewReader(req.Stdin)
	}
	if stdout != nil {
		cmd.Stdout = stdout
	}
	if stderr != nil {
		cmd.Stderr = stderr
	}
	if len(req.Env) > 0 {
		env := os.Environ()
		for k, v := range req.Env {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
	}

	err := cmd.Run()
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	return -1, err
}

func (d *Driver) ReadFile(ctx context.Context, sb *sandbox.Sandbox, path string) ([]byte, error) {
	target, err := d.resolvePath(sb, path)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(target)
}

func (d *Driver) WriteFile(ctx context.Context, sb *sandbox.Sandbox, path string, data []byte, mode uint32) error {
	target, err := d.resolvePath(sb, path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	return os.WriteFile(target, data, os.FileMode(mode))
}

func (d *Driver) ListDir(ctx context.Context, sb *sandbox.Sandbox, path string) ([]sandbox.FileEntry, error) {
	target, err := d.resolvePath(sb, path)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		return nil, err
	}
	out := make([]sandbox.FileEntry, 0, len(entries))
	for _, e := range entries {
		info, _ := e.Info()
		var size int64
		var mode string
		var modTime time.Time
		if info != nil {
			size = info.Size()
			mode = info.Mode().String()
			modTime = info.ModTime()
		}
		out = append(out, sandbox.FileEntry{
			Name:    e.Name(),
			Path:    filepath.ToSlash(filepath.Join(sandbox.DefaultWorkspaceDir, e.Name())),
			IsDir:   e.IsDir(),
			Size:    size,
			Mode:    mode,
			ModTime: modTime,
		})
	}
	return out, nil
}

func (d *Driver) ExportTar(ctx context.Context, sb *sandbox.Sandbox, path string) (io.ReadCloser, error) {
	d.mu.RLock()
	root := d.dirs[sb.ID]
	d.mu.RUnlock()
	if root == "" {
		return nil, fmt.Errorf("%w: %s", sandbox.ErrSandboxNotFound, sb.ID)
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	err := filepath.Walk(root, func(p string, info os.FileInfo, walkErr error) error {
		if walkErr != nil || p == root {
			return walkErr
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = "workspace/" + filepath.ToSlash(rel)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(tw, f)
			_ = f.Close()
			return copyErr
		}
		return nil
	})
	_ = tw.Close()
	if err != nil {
		return nil, err
	}
	return io.NopCloser(&buf), nil
}

func (d *Driver) ImportTar(ctx context.Context, sb *sandbox.Sandbox, dstPath string, r io.Reader) error {
	d.mu.RLock()
	root := d.dirs[sb.ID]
	d.mu.RUnlock()
	if root == "" {
		return fmt.Errorf("%w: %s", sandbox.ErrSandboxNotFound, sb.ID)
	}

	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(filepath.ToSlash(hdr.Name), "workspace/")
		name = strings.TrimPrefix(name, "/")
		if name == "" || strings.Contains(name, "..") {
			continue
		}
		target := filepath.Join(root, filepath.FromSlash(name))
		if hdr.Typeflag == tar.TypeDir {
			_ = os.MkdirAll(target, 0o755)
			continue
		}
		_ = os.MkdirAll(filepath.Dir(target), 0o755)
		f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode))
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(f, tr)
		_ = f.Close()
		if copyErr != nil {
			return copyErr
		}
	}
	return nil
}

func (d *Driver) Destroy(ctx context.Context, sb *sandbox.Sandbox) error {
	d.mu.Lock()
	dir := d.dirs[sb.ID]
	delete(d.dirs, sb.ID)
	d.mu.Unlock()
	if dir != "" && sb.Config.WorkspaceHostPath == "" {
		return os.RemoveAll(dir)
	}
	return nil
}

// WorkspaceDir returns the host directory for a local sandbox ID.
func (d *Driver) WorkspaceDir(id string) string {
	d.mu.RLock()
	dir := d.dirs[id]
	d.mu.RUnlock()
	return dir
}

// ClearWorkspace removes all contents inside the local sandbox workspace directory.
func (d *Driver) ClearWorkspace(ctx context.Context, sb *sandbox.Sandbox) error {
	d.mu.RLock()
	dir := d.dirs[sb.ID]
	d.mu.RUnlock()
	if dir == "" {
		return fmt.Errorf("%w: %s", sandbox.ErrSandboxNotFound, sb.ID)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// Stats returns workspace disk usage as basic telemetry for local sandboxes.
func (d *Driver) Stats(ctx context.Context, sb *sandbox.Sandbox) (*sandbox.SandboxStats, error) {
	d.mu.RLock()
	dir := d.dirs[sb.ID]
	d.mu.RUnlock()
	if dir == "" {
		return nil, fmt.Errorf("%w: %s", sandbox.ErrSandboxNotFound, sb.ID)
	}
	var totalBytes uint64
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && info != nil && info.Mode().IsRegular() {
			totalBytes += uint64(info.Size())
		}
		return nil
	})
	return &sandbox.SandboxStats{
		SandboxID:   sb.ID,
		Driver:      d.Name(),
		Status:      sb.Status,
		MemoryBytes: totalBytes,
	}, nil
}

// CloneWorkspace performs zero-copy hardlink cloning (with copy fallback) from srcID to dstID.
func (d *Driver) CloneWorkspace(srcID, dstID string) error {
	d.mu.RLock()
	srcDir := d.dirs[srcID]
	dstDir := d.dirs[dstID]
	d.mu.RUnlock()
	if srcDir == "" {
		return fmt.Errorf("%w: %s", sandbox.ErrSandboxNotFound, srcID)
	}
	if dstDir == "" {
		return fmt.Errorf("%w: %s", sandbox.ErrSandboxNotFound, dstID)
	}
	return filepath.Walk(srcDir, func(p string, info os.FileInfo, err error) error {
		if err != nil || p == srcDir {
			return err
		}
		rel, _ := filepath.Rel(srcDir, p)
		dstPath := filepath.Join(dstDir, rel)
		if info.IsDir() {
			return os.MkdirAll(dstPath, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		_ = os.MkdirAll(filepath.Dir(dstPath), 0o755)
		if err := os.Link(p, dstPath); err == nil {
			return nil
		}
		data, rErr := os.ReadFile(p)
		if rErr != nil {
			return rErr
		}
		return os.WriteFile(dstPath, data, info.Mode())
	})
}
