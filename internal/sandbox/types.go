package sandbox

import (
	"context"
	"io"
	"time"
)

const (
	NetworkNone      = "none"
	NetworkAllowlist = "allowlist"
	NetworkBridge    = "bridge"

	ProfileCoding = "coding"
	ProfilePython = "python"
	ProfileNode   = "node"
	ProfileGPU    = "gpu"

	StatusCreating  = "creating"
	StatusRunning   = "running"
	StatusStopped   = "stopped"
	StatusDestroyed = "destroyed"

	DefaultWorkspaceDir = "/workspace"
)

// ResourceLimits constrains CPU, memory, and process count inside a sandbox.
type ResourceLimits struct {
	MemoryMB  int64   `json:"memory_mb"`
	CPUs      float64 `json:"cpus"`
	PIDsLimit int64   `json:"pids_limit"`
}

// DefaultLimits returns conservative resource limits for a local agent sandbox.
func DefaultLimits() ResourceLimits {
	return ResourceLimits{
		MemoryMB:  512,
		CPUs:      1.0,
		PIDsLimit: 128,
	}
}

// SandboxConfig defines how a sandbox should be provisioned.
type SandboxConfig struct {
	ID                string            `json:"id,omitempty"`
	TenantID          string            `json:"tenant_id,omitempty"`
	Spec              string            `json:"spec,omitempty"`
	Profile           string            `json:"profile,omitempty"`
	Template          string            `json:"template,omitempty"`
	Image             string            `json:"image,omitempty"`
	Volume            string            `json:"volume,omitempty"`
	VolumeReadOnly    bool              `json:"volume_read_only,omitempty"`
	GPUs              int               `json:"gpus,omitempty"`
	GPUDeviceIDs      []string          `json:"gpu_device_ids,omitempty"`
	Secrets           []string          `json:"secrets,omitempty"`
	WorkspaceHostPath string            `json:"workspace_host_path,omitempty"`
	NetworkMode       string            `json:"network_mode,omitempty"`
	AllowedDomains    []string          `json:"allowed_domains,omitempty"`
	Env               map[string]string `json:"env,omitempty"`
	Limits            ResourceLimits    `json:"limits,omitempty"`
	TTL               time.Duration     `json:"ttl,omitempty"`
	ReadOnlyRootfs    *bool             `json:"read_only_rootfs,omitempty"`
	ProxyURL          string            `json:"proxy_url,omitempty"`
	Runtime           string            `json:"runtime,omitempty"`
	Region            string            `json:"region,omitempty"`
	Tags              []string          `json:"tags,omitempty"`
}

// Sandbox represents a live or recently stopped sandbox instance.
type Sandbox struct {
	ID        string        `json:"id"`
	TenantID  string        `json:"tenant_id,omitempty"`
	DriverID  string        `json:"driver_id"`
	Profile   string        `json:"profile"`
	Image     string        `json:"image"`
	Status    string        `json:"status"`
	CreatedAt time.Time     `json:"created_at"`
	ExpiresAt time.Time     `json:"expires_at"`
	Config    SandboxConfig `json:"config"`
}

// ExecRequest specifies a command to run inside a sandbox.
type ExecRequest struct {
	Cmd     []string          `json:"cmd,omitempty"`
	Shell   string            `json:"shell,omitempty"`
	WorkDir string            `json:"work_dir,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Timeout time.Duration     `json:"timeout,omitempty"`
	Stdin   string            `json:"stdin,omitempty"`
}

// ExecResult holds the output and exit status of a completed command.
type ExecResult struct {
	ExitCode int           `json:"exit_code"`
	Stdout   string        `json:"stdout"`
	Stderr   string        `json:"stderr"`
	Duration time.Duration `json:"duration"`
	TimedOut bool          `json:"timed_out"`
}

// FileEntry describes a file or directory inside a sandbox.
type FileEntry struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	IsDir   bool      `json:"is_dir"`
	Size    int64     `json:"size"`
	Mode    string    `json:"mode"`
	ModTime time.Time `json:"mod_time"`
}

// SandboxStats reports live resource usage telemetry for a sandbox.
type SandboxStats struct {
	SandboxID   string  `json:"sandbox_id"`
	Driver      string  `json:"driver"`
	Status      string  `json:"status"`
	MemoryBytes uint64  `json:"memory_bytes"`
	CPUPercent  float64 `json:"cpu_percent"`
	PIDs        uint64  `json:"pids"`
}

// StatsProvider is an optional interface Drivers can implement for live telemetry.
type StatsProvider interface {
	Stats(ctx context.Context, sb *Sandbox) (*SandboxStats, error)
}

// Pauser is an optional interface Drivers can implement to freeze/resume idle sandboxes.
type Pauser interface {
	Pause(ctx context.Context, sb *Sandbox) error
	Unpause(ctx context.Context, sb *Sandbox) error
}

// Driver abstracts the underlying isolation backend (Docker, Firecracker, Wasm, etc.).
type Driver interface {
	Name() string
	Ping(ctx context.Context) error
	Create(ctx context.Context, cfg SandboxConfig) (*Sandbox, error)
	Exec(ctx context.Context, sb *Sandbox, req ExecRequest) (*ExecResult, error)
	ExecStream(ctx context.Context, sb *Sandbox, req ExecRequest, stdout, stderr io.Writer) (int, error)
	ReadFile(ctx context.Context, sb *Sandbox, path string) ([]byte, error)
	WriteFile(ctx context.Context, sb *Sandbox, path string, data []byte, mode uint32) error
	ListDir(ctx context.Context, sb *Sandbox, path string) ([]FileEntry, error)
	ExportTar(ctx context.Context, sb *Sandbox, path string) (io.ReadCloser, error)
	ImportTar(ctx context.Context, sb *Sandbox, path string, r io.Reader) error
	Destroy(ctx context.Context, sb *Sandbox) error
}
