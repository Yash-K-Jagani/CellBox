package osbox

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"cellbox/internal/sandbox"
)

var bufPool = sync.Pool{
	New: func() any { return new(bytes.Buffer) },
}

// Driver implements sandbox.Driver using OS-native kernel isolation:
// - Windows: Job Objects (memory cap, active process limit, CPU rate, kill-on-close)
// - Linux: PID/Mount/IPC/UTS namespaces + process-group kill + rlimits
// - macOS/Unix: Process-group kill + sanitized environment
type Driver struct {
	mu   sync.RWMutex
	dirs map[string]string // sandboxID -> isolated root dir
}

// NewDriver creates an OS-level sandbox Driver.
func NewDriver() *Driver {
	return &Driver{
		dirs: make(map[string]string),
	}
}

func (d *Driver) Name() string { return "osbox" }

func (d *Driver) Ping(ctx context.Context) error { return nil }

func (d *Driver) Create(ctx context.Context, cfg sandbox.SandboxConfig) (*sandbox.Sandbox, error) {
	dir := cfg.WorkspaceHostPath
	if dir == "" {
		var err error
		dir, err = os.MkdirTemp("", "cellbox-os-"+cfg.ID+"-")
		if err != nil {
			return nil, fmt.Errorf("create osbox workspace: %w", err)
		}
	}
	_ = os.MkdirAll(filepath.Join(dir, ".tmp"), 0o755)

	d.mu.Lock()
	d.dirs[cfg.ID] = dir
	d.mu.Unlock()

	now := time.Now()
	return &sandbox.Sandbox{
		ID:        cfg.ID,
		DriverID:  dir,
		Profile:   cfg.Profile,
		Image:     "os-native",
		Status:    sandbox.StatusRunning,
		CreatedAt: now,
		ExpiresAt: now.Add(cfg.TTL),
		Config:    cfg,
	}, nil
}

// WorkspaceDir returns the host directory for an osbox sandbox ID.
func (d *Driver) WorkspaceDir(id string) string {
	d.mu.RLock()
	dir := d.dirs[id]
	d.mu.RUnlock()
	return dir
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
	absRoot, _ := filepath.Abs(root)
	absTarget, _ := filepath.Abs(target)
	if absTarget != absRoot && !strings.HasPrefix(absTarget, absRoot+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: escapes osbox workspace", sandbox.ErrUnsafePath)
	}
	return absTarget, nil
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
	return runIsolatedProcess(ctx, d, sb, root, req, stdout, stderr)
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
		for i := 0; i < 5; i++ {
			if err := os.RemoveAll(dir); err == nil {
				return nil
			}
			time.Sleep(20 * time.Millisecond)
		}
		return os.RemoveAll(dir)
	}
	return nil
}

// ClearWorkspace removes all contents inside the osbox workspace directory.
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

// Stats returns workspace size telemetry for osbox sandboxes.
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

// sanitizedEnv builds a clean process environment isolating HOME/TMP and stripping host secrets.
func sanitizedEnv(root string, extra map[string]string) []string {
	tmpDir := filepath.Join(root, ".tmp")
	_ = os.MkdirAll(tmpDir, 0o755)

	secretPrefixes := []string{
		"AWS_", "AZURE_", "GCP_", "GOOGLE_", "OPENAI_", "ANTHROPIC_",
		"GITHUB_", "GITLAB_", "NPM_", "PYPI_", "DOCKER_", "CELLBOX_API_KEY",
	}

	var out []string
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(k)
		if upper == "HOME" || upper == "USERPROFILE" || upper == "TMP" || upper == "TEMP" || upper == "TMPDIR" {
			continue
		}
		skip := false
		for _, pref := range secretPrefixes {
			if strings.HasPrefix(upper, pref) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}

	out = append(out,
		"HOME="+root,
		"USERPROFILE="+root,
		"TMP="+tmpDir,
		"TEMP="+tmpDir,
		"TMPDIR="+tmpDir,
	)
	for k, v := range extra {
		out = append(out, k+"="+v)
	}
	return out
}
