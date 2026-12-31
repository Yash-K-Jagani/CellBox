package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cellbox/internal/policy"
)

var (
	ErrSandboxNotFound    = errors.New("sandbox not found")
	ErrInvalidRequest     = errors.New("invalid request")
	ErrMaxSandboxesReached = errors.New("maximum concurrent sandboxes limit reached")
)

const (
	DefaultTTL          = 30 * time.Minute
	DefaultExecTimeout  = 30 * time.Second
	DefaultMaxSandboxes = 32
)

// Manager orchestrates sandbox lifecycles, validation, and TTL cleanup.
type Manager struct {
	driver       Driver
	mu           sync.RWMutex
	sandboxes    map[string]*Sandbox
	lastActivity map[string]*atomic.Int64
	maxSandboxes int
	policy       atomic.Pointer[policy.Engine]
}

// NewManager creates a Manager backed by the given Driver.
func NewManager(driver Driver) *Manager {
	eng, _ := policy.NewEngine(policy.DefaultPolicy())
	m := &Manager{
		driver:       driver,
		sandboxes:    make(map[string]*Sandbox),
		lastActivity: make(map[string]*atomic.Int64),
		maxSandboxes: DefaultMaxSandboxes,
	}
	m.policy.Store(eng)
	return m
}

// SetPolicy attaches a policy Engine to the Manager.
func (m *Manager) SetPolicy(e *policy.Engine) {
	m.policy.Store(e)
}

// Policy returns the active policy Engine.
func (m *Manager) Policy() *policy.Engine {
	return m.policy.Load()
}

// SetMaxSandboxes sets the maximum number of concurrent sandboxes (0 = unlimited).
func (m *Manager) SetMaxSandboxes(n int) {
	m.mu.Lock()
	m.maxSandboxes = n
	m.mu.Unlock()
}

// Driver returns the underlying Driver.
func (m *Manager) Driver() Driver {
	return m.driver
}

// NormalizeConfig applies spec presets and safe defaults to a SandboxConfig.
func NormalizeConfig(cfg SandboxConfig) SandboxConfig {
	if cfg.Spec != "" {
		if applied, ok := ApplySpec(cfg, cfg.Spec); ok {
			cfg = applied
		}
	}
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
	if eng := m.Policy(); eng != nil {
		if err := eng.CheckCreate(cfg.Image, cfg.Limits.MemoryMB, cfg.GPUs, int(cfg.TTL.Seconds())); err != nil {
			return nil, err
		}
	}

	m.mu.RLock()
	atLimit := m.maxSandboxes > 0 && len(m.sandboxes) >= m.maxSandboxes
	m.mu.RUnlock()
	if atLimit {
		return nil, fmt.Errorf("%w (%d)", ErrMaxSandboxesReached, m.maxSandboxes)
	}

	sb, err := m.driver.Create(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create sandbox: %w", err)
	}
	if cfg.TenantID != "" {
		sb.TenantID = cfg.TenantID
	}

	m.mu.Lock()
	m.sandboxes[sb.ID] = sb
	ts := &atomic.Int64{}
	ts.Store(time.Now().UnixNano())
	m.lastActivity[sb.ID] = ts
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

func (m *Manager) touchAndWake(ctx context.Context, id string) (*Sandbox, error) {
	m.mu.RLock()
	sb, ok := m.sandboxes[id]
	ts := m.lastActivity[id]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrSandboxNotFound, id)
	}
	if ts != nil {
		ts.Store(time.Now().UnixNano())
	}
	if sb.Status == "paused" {
		if pauser, ok := m.driver.(Pauser); ok {
			if err := pauser.Unpause(ctx, sb); err != nil {
				return nil, err
			}
		}
	}
	return sb, nil
}

// Exec runs a command inside the specified sandbox.
func (m *Manager) Exec(ctx context.Context, id string, req ExecRequest) (*ExecResult, error) {
	sb, err := m.touchAndWake(ctx, id)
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
	if eng := m.Policy(); eng != nil {
		cmdStr := req.Shell
		if cmdStr == "" {
			cmdStr = strings.Join(req.Cmd, " ")
		}
		if err := eng.CheckExec(id, cmdStr); err != nil {
			return nil, err
		}
	}
	res, err := m.driver.Exec(ctx, sb, req)
	if res != nil {
		if eng := m.Policy(); eng != nil {
			res.Stdout = eng.TruncateOutput(res.Stdout)
			res.Stderr = eng.TruncateOutput(res.Stderr)
		}
	}
	return res, err
}

// ExecStream runs a command and streams stdout/stderr to the provided writers.
func (m *Manager) ExecStream(ctx context.Context, id string, req ExecRequest, stdout, stderr io.Writer) (int, error) {
	sb, err := m.touchAndWake(ctx, id)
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
	if eng := m.Policy(); eng != nil {
		cmdStr := req.Shell
		if cmdStr == "" {
			cmdStr = strings.Join(req.Cmd, " ")
		}
		if err := eng.CheckExec(id, cmdStr); err != nil {
			return -1, err
		}
	}
	return m.driver.ExecStream(ctx, sb, req, stdout, stderr)
}

// ReadFile reads a file from the sandbox.
func (m *Manager) ReadFile(ctx context.Context, id, path string) ([]byte, error) {
	sb, err := m.touchAndWake(ctx, id)
	if err != nil {
		return nil, err
	}
	cleanPath, err := CleanContainerPath(path)
	if err != nil {
		return nil, err
	}
	return m.driver.ReadFile(ctx, sb, cleanPath)
}

// WriteFile writes a file into the sandbox.
func (m *Manager) WriteFile(ctx context.Context, id, path string, data []byte, mode uint32) error {
	sb, err := m.touchAndWake(ctx, id)
	if err != nil {
		return err
	}
	cleanPath, err := CleanContainerPath(path)
	if err != nil {
		return err
	}
	if eng := m.Policy(); eng != nil {
		if err := eng.CheckWrite(cleanPath); err != nil {
			return err
		}
	}
	if mode == 0 {
		mode = 0o644
	}
	return m.driver.WriteFile(ctx, sb, cleanPath, data, mode)
}

// WriteFiles writes multiple files into /workspace in a single tar import.
func (m *Manager) WriteFiles(ctx context.Context, id string, files map[string][]byte) error {
	sb, err := m.touchAndWake(ctx, id)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return nil
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	now := time.Now()
	for rawPath, data := range files {
		cleanPath, err := CleanWorkspacePath(rawPath)
		if err != nil {
			return err
		}
		if eng := m.Policy(); eng != nil {
			if err := eng.CheckWrite(cleanPath); err != nil {
				return err
			}
		}
		rel := cleanPath
		if cleanPath == DefaultWorkspaceDir {
			return fmt.Errorf("%w: cannot overwrite /workspace directory as a file", ErrInvalidRequest)
		}
		rel = cleanPath[len(DefaultWorkspaceDir)+1:]
		hdr := &tar.Header{
			Name:    rel,
			Mode:    0o644,
			Size:    int64(len(data)),
			ModTime: now,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return fmt.Errorf("write tar header for %s: %w", rel, err)
		}
		if _, err := tw.Write(data); err != nil {
			return fmt.Errorf("write tar body for %s: %w", rel, err)
		}
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("close batch tar writer: %w", err)
	}
	return m.driver.ImportTar(ctx, sb, DefaultWorkspaceDir, &buf)
}

// ListDir lists directory entries inside the sandbox.
func (m *Manager) ListDir(ctx context.Context, id, path string) ([]FileEntry, error) {
	sb, err := m.touchAndWake(ctx, id)
	if err != nil {
		return nil, err
	}
	if path == "" {
		path = DefaultWorkspaceDir
	}
	cleanPath, err := CleanContainerPath(path)
	if err != nil {
		return nil, err
	}
	return m.driver.ListDir(ctx, sb, cleanPath)
}

// ExportTar exports a directory or file from the sandbox as a tar stream.
func (m *Manager) ExportTar(ctx context.Context, id, path string) (io.ReadCloser, error) {
	sb, err := m.touchAndWake(ctx, id)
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
	sb, err := m.touchAndWake(ctx, id)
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
	delete(m.lastActivity, id)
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

// StartIdlePauser periodically pauses sandboxes that have been idle longer than idleTimeout.
func (m *Manager) StartIdlePauser(ctx context.Context, idleTimeout, checkInterval time.Duration) {
	if idleTimeout <= 0 {
		return
	}
	if checkInterval <= 0 {
		checkInterval = 30 * time.Second
	}
	ticker := time.NewTicker(checkInterval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				m.pauseIdle(ctx, now, idleTimeout)
			}
		}
	}()
}

func (m *Manager) pauseIdle(ctx context.Context, now time.Time, idleTimeout time.Duration) {
	pauser, ok := m.driver.(Pauser)
	if !ok {
		return
	}
	m.mu.RLock()
	var toPause []*Sandbox
	idleNano := idleTimeout.Nanoseconds()
	nowNano := now.UnixNano()
	for id, sb := range m.sandboxes {
		if sb.Status == StatusRunning {
			if ts, ok := m.lastActivity[id]; ok && (nowNano-ts.Load()) > idleNano {
				toPause = append(toPause, sb)
			}
		}
	}
	m.mu.RUnlock()

	for _, sb := range toPause {
		_ = pauser.Pause(ctx, sb)
	}
}

func newSandboxID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("cb-%d", time.Now().UnixNano())
	}
	return "cb-" + hex.EncodeToString(b[:])
}
