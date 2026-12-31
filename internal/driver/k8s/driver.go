package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"cellbox/internal/sandbox"
)

// Driver implements sandbox.Driver using hardened Kubernetes Pods via kubectl.
type Driver struct {
	namespace    string
	defaultImage string
	mu           sync.RWMutex
	pods         map[string]string
}

// NewDriver creates a Kubernetes sandbox driver targeting namespace (default "default").
func NewDriver(namespace, defaultImage string) *Driver {
	if namespace == "" {
		namespace = "default"
	}
	if defaultImage == "" {
		defaultImage = "cellbox-base:latest"
	}
	return &Driver{
		namespace:    namespace,
		defaultImage: defaultImage,
		pods:         make(map[string]string),
	}
}

func (d *Driver) Name() string { return "k8s" }

func (d *Driver) Ping(ctx context.Context) error {
	return exec.CommandContext(ctx, "kubectl", "version", "--client").Run()
}

// BuildPodManifest constructs a hardened Kubernetes Pod JSON manifest for cfg.
func (d *Driver) BuildPodManifest(cfg sandbox.SandboxConfig, podName string) map[string]any {
	img := cfg.Image
	if img == "" {
		img = d.defaultImage
	}
	var envList []map[string]string
	for k, v := range cfg.Env {
		envList = append(envList, map[string]string{"name": k, "value": v})
	}
	roRoot := cfg.ReadOnlyRootfs == nil || *cfg.ReadOnlyRootfs
	memLimit := fmt.Sprintf("%dMi", maxInt64(cfg.Limits.MemoryMB, 512))
	cpuLimit := fmt.Sprintf("%.2f", maxFloat64(cfg.Limits.CPUs, 1.0))

	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata": map[string]any{
			"name":      podName,
			"namespace": d.namespace,
			"labels":    map[string]string{"app": "cellbox", "sandbox_id": cfg.ID},
		},
		"spec": map[string]any{
			"restartPolicy":                "Never",
			"automountServiceAccountToken": false,
			"containers": []map[string]any{
				{
					"name":       "sandbox",
					"image":      img,
					"command":    []string{"sleep", "infinity"},
					"workingDir": sandbox.DefaultWorkspaceDir,
					"env":        envList,
					"securityContext": map[string]any{
						"allowPrivilegeEscalation": false,
						"readOnlyRootFilesystem":   roRoot,
						"capabilities":             map[string]any{"drop": []string{"ALL"}},
					},
					"resources": map[string]any{
						"limits": map[string]string{"memory": memLimit, "cpu": cpuLimit},
					},
					"volumeMounts": []map[string]string{
						{"name": "workspace", "mountPath": sandbox.DefaultWorkspaceDir},
						{"name": "tmp", "mountPath": "/tmp"},
					},
				},
			},
			"volumes": []map[string]any{
				{"name": "workspace", "emptyDir": map[string]any{}},
				{"name": "tmp", "emptyDir": map[string]any{}},
			},
		},
	}
}

func maxInt64(v, def int64) int64 {
	if v > 0 {
		return v
	}
	return def
}

func maxFloat64(v, def float64) float64 {
	if v > 0 {
		return v
	}
	return def
}

func (d *Driver) Create(ctx context.Context, cfg sandbox.SandboxConfig) (*sandbox.Sandbox, error) {
	podName := "cellbox-" + strings.ToLower(cfg.ID)
	manifest, _ := json.Marshal(d.BuildPodManifest(cfg, podName))
	cmd := exec.CommandContext(ctx, "kubectl", "apply", "-f", "-")
	cmd.Stdin = bytes.NewReader(manifest)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("kubectl apply failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	_ = exec.CommandContext(ctx, "kubectl", "-n", d.namespace, "wait", "--for=condition=Ready", "pod/"+podName, "--timeout=60s").Run()
	d.mu.Lock()
	d.pods[cfg.ID] = podName
	d.mu.Unlock()
	now := time.Now()
	img := cfg.Image
	if img == "" {
		img = d.defaultImage
	}
	return &sandbox.Sandbox{
		ID:        cfg.ID,
		DriverID:  podName,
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
	args := []string{"-n", d.namespace, "exec"}
	if req.Stdin != "" {
		args = append(args, "-i")
	}
	args = append(args, sb.DriverID, "--")
	if len(req.Cmd) > 0 {
		args = append(args, req.Cmd...)
	} else {
		args = append(args, "/bin/sh", "-c", req.Shell)
	}
	cmd := exec.CommandContext(ctx, "kubectl", args...)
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
	if err != nil || res.ExitCode != 0 {
		return nil, fmt.Errorf("k8s read %s failed", cleaned)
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
	if err != nil || res.ExitCode != 0 {
		return fmt.Errorf("k8s write %s failed", cleaned)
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
		return nil, fmt.Errorf("k8s list %s failed", cleaned)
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
	out, err := exec.CommandContext(ctx, "kubectl", "-n", d.namespace, "exec", sb.DriverID, "--", "tar", "-cf", "-", "-C", filepath.ToSlash(filepath.Dir(cleaned)), filepath.Base(cleaned)).Output()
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
	cmd := exec.CommandContext(ctx, "kubectl", "-n", d.namespace, "exec", "-i", sb.DriverID, "--", "tar", "-xf", "-", "-C", cleaned)
	cmd.Stdin = r
	return cmd.Run()
}

func (d *Driver) Destroy(ctx context.Context, sb *sandbox.Sandbox) error {
	d.mu.Lock()
	delete(d.pods, sb.ID)
	d.mu.Unlock()
	return exec.CommandContext(ctx, "kubectl", "-n", d.namespace, "delete", "pod", sb.DriverID, "--ignore-not-found").Run()
}
