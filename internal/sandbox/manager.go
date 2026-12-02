package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

var (
	ErrSandboxNotFound = errors.New("sandbox not found")
	ErrInvalidRequest  = errors.New("invalid request")
)

const (
	DefaultTTL         = 30 * time.Minute
	DefaultExecTimeout = 30 * time.Second
)

// Manager orchestrates sandbox lifecycles, validation, and TTL cleanup.
type Manager struct {
	driver    Driver
	mu        sync.RWMutex
	sandboxes map[string]*Sandbox
}

// NewManager creates a Manager backed by the given Driver.
func NewManager(driver Driver) *Manager {
	return &Manager{
		driver:    driver,
		sandboxes: make(map[string]*Sandbox),
	}
}

// Driver returns the underlying Driver.
func (m *Manager) Driver() Driver {
	return m.driver
}

// NormalizeConfig applies safe defaults to a SandboxConfig.
func NormalizeConfig(cfg SandboxConfig) SandboxConfig {
	if cfg.ID == "" {
		cfg.ID = newSandboxID()
	}
	if cfg.Profile == "" {
		cfg.Profile = ProfileCoding
	}
	if cfg.NetworkMode == "" {
		cfg.NetworkMode = NetworkNone
	}
	if cfg.Limits.MemoryMB <= 0 {
		cfg.Limits.MemoryMB = DefaultLimits().MemoryMB
	}
	if cfg.Limits.CPUs <= 0 {
		cfg.Limits.CPUs = DefaultLimits().CPUs
	}
	if cfg.Limits.PIDsLimit <= 0 {
		cfg.Limits.PIDsLimit = DefaultLimits().PIDsLimit
	}
	if cfg.TTL <= 0 {
		cfg.TTL = DefaultTTL
	}
	if cfg.ReadOnlyRootfs == nil {
		ro := true
		cfg.ReadOnlyRootfs = &ro
	}
	return cfg
}

// Create provisions a new sandbox and registers it.
func (m *Manager) Create(ctx context.Context, cfg SandboxConfig) (*Sandbox, error) {
	cfg = NormalizeConfig(cfg)

	sb, err := m.driver.Create(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create sandbox: %w", err)
	}

	m.mu.Lock()
	m.sandboxes[sb.ID] = sb
	m.mu.Unlock()

	return sb, nil
}

// Get returns a sandbox by ID.
func (m *Manager) Get(id string) (*Sandbox, error) {
	m.mu.RLock()
	sb, ok := m.sandboxes[id]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrSandboxNotFound, id)
	}
	return sb, nil
}

// List returns a snapshot of all tracked sandboxes.
func (m *Manager) List() []*Sandbox {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*Sandbox, 0, len(m.sandboxes))
	for _, sb := range m.sandboxes {
		out = append(out, sb)
	}
	return out
}

// Exec runs a command inside the specified sandbox.
func (m *Manager) Exec(ctx context.Context, id string, req ExecRequest) (*ExecResult, error) {
	sb, err := m.Get(id)
	if err != nil {
		return nil, err
	}
	if len(req.Cmd) == 0 && req.Shell == "" {
		return nil, fmt.Errorf("%w: either cmd or shell must be provided", ErrInvalidRequest)
	}
	if req.WorkDir == "" {
		req.WorkDir = DefaultWorkspaceDir
	}
	if req.Timeout <= 0 {
		req.Timeout = DefaultExecTimeout
	}
	return m.driver.Exec(ctx, sb, req)
}

// ExecStream runs a command and streams stdout/stderr to the provided writers.
func (m *Manager) ExecStream(ctx context.Context, id string, req ExecRequest, stdout, stderr io.Writer) (int, error) {
	sb, err := m.Get(id)
	if err != nil {
		return -1, err
	}
	if len(req.Cmd) == 0 && req.Shell == "" {
		return -1, fmt.Errorf("%w: either cmd or shell must be provided", ErrInvalidRequest)
	}
	if req.WorkDir == "" {
		req.WorkDir = DefaultWorkspaceDir
	}
	if req.Timeout <= 0 {
		req.Timeout = DefaultExecTimeout
	}
	return m.driver.ExecStream(ctx, sb, req, stdout, stderr)
}

// ReadFile reads a file from the sandbox.
func (m *Manager) ReadFile(ctx context.Context, id, path string) ([]byte, error) {
	sb, err := m.Get(id)
	if err != nil {
		return nil, err
	}
	return m.driver.ReadFile(ctx, sb, path)
}

// WriteFile writes a file into the sandbox.
func (m *Manager) WriteFile(ctx context.Context, id, path string, data []byte, mode uint32) error {
	sb, err := m.Get(id)
	if err != nil {
		return err
	}
	if mode == 0 {
		mode = 0o644
	}
	return m.driver.WriteFile(ctx, sb, path, data, mode)
}

// ListDir lists directory entries inside the sandbox.
func (m *Manager) ListDir(ctx context.Context, id, path string) ([]FileEntry, error) {
	sb, err := m.Get(id)
	if err != nil {
		return nil, err
	}
	if path == "" {
		path = DefaultWorkspaceDir
	}
	return m.driver.ListDir(ctx, sb, path)
}

// ExportTar exports a directory or file from the sandbox as a tar stream.
func (m *Manager) ExportTar(ctx context.Context, id, path string) (io.ReadCloser, error) {
	sb, err := m.Get(id)
	if err != nil {
		return nil, err
	}
	if path == "" {
		path = DefaultWorkspaceDir
	}
	return m.driver.ExportTar(ctx, sb, path)
}

// ImportTar imports a tar stream into a directory inside the sandbox.
func (m *Manager) ImportTar(ctx context.Context, id, path string, r io.Reader) error {
	sb, err := m.Get(id)
	if err != nil {
		return err
	}
	if path == "" {
		path = DefaultWorkspaceDir
	}
	return m.driver.ImportTar(ctx, sb, path, r)
}

// Destroy terminates and removes a sandbox.
func (m *Manager) Destroy(ctx context.Context, id string) error {
	sb, err := m.Get(id)
	if err != nil {
		return err
	}
	if err := m.driver.Destroy(ctx, sb); err != nil {
		return fmt.Errorf("destroy sandbox %s: %w", id, err)
	}
	m.mu.Lock()
	sb.Status = StatusDestroyed
	delete(m.sandboxes, id)
	m.mu.Unlock()
	return nil
}

// DestroyAll terminates all tracked sandboxes.
func (m *Manager) DestroyAll(ctx context.Context) error {
	sandboxes := m.List()
	var firstErr error
	for _, sb := range sandboxes {
		if err := m.Destroy(ctx, sb.ID); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// StartReaper periodically destroys sandboxes whose TTL has expired.
func (m *Manager) StartReaper(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	ticker := time.NewTicker(interval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				m.reapExpired(ctx, now)
			}
		}
	}()
}

func (m *Manager) reapExpired(ctx context.Context, now time.Time) {
	m.mu.RLock()
	var expired []string
	for id, sb := range m.sandboxes {
		if !sb.ExpiresAt.IsZero() && now.After(sb.ExpiresAt) {
			expired = append(expired, id)
		}
	}
	m.mu.RUnlock()

	for _, id := range expired {
		_ = m.Destroy(ctx, id)
	}
}

func newSandboxID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("cb-%d", time.Now().UnixNano())
	}
	return "cb-" + hex.EncodeToString(b[:])
}
