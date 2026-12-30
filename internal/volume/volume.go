package volume

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	ErrVolumeNotFound = errors.New("volume not found")
	ErrVolumeExists   = errors.New("volume already exists")
)

// Volume is a named persistent host directory that can be mounted as /workspace across sandboxes.
type Volume struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	HostPath  string    `json:"host_path"`
	CreatedAt time.Time `json:"created_at"`
}

// Manager creates, lists, and deletes persistent CellBox volumes.
type Manager struct {
	baseDir string
	mu      sync.RWMutex
	vols    map[string]Volume // keyed by Name
}

// NewManager creates a volume Manager storing data under baseDir.
func NewManager(baseDir string) *Manager {
	if baseDir == "" {
		baseDir = filepath.Join(os.TempDir(), "cellbox-volumes")
	}
	return &Manager{
		baseDir: baseDir,
		vols:    make(map[string]Volume),
	}
}

// Create provisions a named persistent volume.
func (m *Manager) Create(name string) (Volume, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, `/\..`) {
		return Volume{}, fmt.Errorf("invalid volume name %q", name)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.vols[name]; exists {
		return Volume{}, fmt.Errorf("%w: %s", ErrVolumeExists, name)
	}

	hostPath := filepath.Join(m.baseDir, name)
	if err := os.MkdirAll(hostPath, 0o755); err != nil {
		return Volume{}, fmt.Errorf("create volume dir: %w", err)
	}

	vol := Volume{
		ID:        "vol-" + randomHex(4),
		Name:      name,
		HostPath:  hostPath,
		CreatedAt: time.Now(),
	}
	m.vols[name] = vol
	return vol, nil
}

// Get retrieves a volume by name or ID.
func (m *Manager) Get(idOrName string) (Volume, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if v, ok := m.vols[idOrName]; ok {
		return v, nil
	}
	for _, v := range m.vols {
		if v.ID == idOrName {
			return v, nil
		}
	}
	return Volume{}, fmt.Errorf("%w: %s", ErrVolumeNotFound, idOrName)
}

// List returns all registered persistent volumes.
func (m *Manager) List() []Volume {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Volume, 0, len(m.vols))
	for _, v := range m.vols {
		out = append(out, v)
	}
	return out
}

// Delete removes a volume and its host directory.
func (m *Manager) Delete(idOrName string) error {
	m.mu.Lock()
	v, ok := m.vols[idOrName]
	if !ok {
		for k, cand := range m.vols {
			if cand.ID == idOrName {
				v = cand
				ok = true
				idOrName = k
				break
			}
		}
	}
	if ok {
		delete(m.vols, v.Name)
	}
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrVolumeNotFound, idOrName)
	}
	return os.RemoveAll(v.HostPath)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
