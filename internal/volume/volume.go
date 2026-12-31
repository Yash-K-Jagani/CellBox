package volume

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	ErrVolumeNotFound = errors.New("volume not found")
	ErrVolumeExists   = errors.New("volume already exists")
	ErrQuotaExceeded  = errors.New("volume disk quota exceeded")
)

// Volume is a named persistent host directory that can be mounted as /workspace across sandboxes.
type Volume struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	HostPath  string    `json:"host_path"`
	MaxBytes  int64     `json:"max_bytes,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// VolumeSnapshot captures an archived point-in-time copy of a volume.
type VolumeSnapshot struct {
	ID        string    `json:"id"`
	VolumeID  string    `json:"volume_id"`
	Label     string    `json:"label,omitempty"`
	SizeBytes int       `json:"size_bytes"`
	CreatedAt time.Time `json:"created_at"`
	data      []byte
}

// Manager creates, lists, and deletes persistent CellBox volumes.
type Manager struct {
	baseDir string
	mu      sync.RWMutex
	vols    map[string]Volume // keyed by Name
	snaps   map[string]VolumeSnapshot
}

// NewManager creates a volume Manager storing data under baseDir.
func NewManager(baseDir string) *Manager {
	if baseDir == "" {
		baseDir = filepath.Join(os.TempDir(), "cellbox-volumes")
	}
	return &Manager{
		baseDir: baseDir,
		vols:    make(map[string]Volume),
		snaps:   make(map[string]VolumeSnapshot),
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

// ExportTarBytes archives the volume directory as a gzipped tar byte slice.
func (m *Manager) ExportTarBytes(idOrName string) ([]byte, error) {
	v, err := m.Get(idOrName)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	walkErr := filepath.Walk(v.HostPath, func(p string, info os.FileInfo, err error) error {
		if err != nil || p == v.HostPath {
			return err
		}
		rel, _ := filepath.Rel(v.HostPath, p)
		rel = filepath.ToSlash(rel)
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = rel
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
	_ = gz.Close()
	if walkErr != nil {
		return nil, walkErr
	}
	return buf.Bytes(), nil
}

// ImportTarBytes extracts a gzipped tar archive into the volume directory.
func (m *Manager) ImportTarBytes(idOrName string, data []byte) error {
	v, err := m.Get(idOrName)
	if err != nil {
		return err
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	absRoot, _ := filepath.Abs(v.HostPath)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		target := filepath.Join(absRoot, filepath.FromSlash(hdr.Name))
		absTarget, _ := filepath.Abs(target)
		if absTarget != absRoot && !strings.HasPrefix(absTarget, absRoot+string(filepath.Separator)) {
			continue
		}
		if hdr.Typeflag == tar.TypeDir {
			_ = os.MkdirAll(absTarget, 0o755)
			continue
		}
		_ = os.MkdirAll(filepath.Dir(absTarget), 0o755)
		f, err := os.OpenFile(absTarget, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)&0o777)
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

// UsageBytes calculates the total regular-file bytes stored in a volume.
func (m *Manager) UsageBytes(idOrName string) (int64, error) {
	v, err := m.Get(idOrName)
	if err != nil {
		return 0, err
	}
	var total int64
	_ = filepath.Walk(v.HostPath, func(p string, info os.FileInfo, err error) error {
		if err == nil && info != nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total, nil
}

// SetQuota sets MaxBytes on an existing volume.
func (m *Manager) SetQuota(idOrName string, maxBytes int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range m.vols {
		if v.ID == idOrName || v.Name == idOrName {
			v.MaxBytes = maxBytes
			m.vols[k] = v
			return nil
		}
	}
	return fmt.Errorf("%w: %s", ErrVolumeNotFound, idOrName)
}

// CreateSnapshot archives a volume's current contents in memory.
func (m *Manager) CreateSnapshot(idOrName, label string) (VolumeSnapshot, error) {
	v, err := m.Get(idOrName)
	if err != nil {
		return VolumeSnapshot{}, err
	}
	data, err := m.ExportTarBytes(v.ID)
	if err != nil {
		return VolumeSnapshot{}, err
	}
	snap := VolumeSnapshot{
		ID:        "vsnap-" + randomHex(4),
		VolumeID:  v.ID,
		Label:     label,
		SizeBytes: len(data),
		CreatedAt: time.Now().UTC(),
		data:      data,
	}
	m.mu.Lock()
	m.snaps[snap.ID] = snap
	m.mu.Unlock()
	return snap, nil
}

// ListSnapshots returns all snapshots for a volume (or all if empty).
func (m *Manager) ListSnapshots(volumeID string) []VolumeSnapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]VolumeSnapshot, 0)
	for _, s := range m.snaps {
		if volumeID == "" || s.VolumeID == volumeID {
			out = append(out, s)
		}
	}
	return out
}

// RestoreSnapshot restores a saved volume snapshot into idOrName.
func (m *Manager) RestoreSnapshot(idOrName, snapID string) error {
	m.mu.RLock()
	snap, ok := m.snaps[snapID]
	m.mu.RUnlock()
	if !ok {
		return fmt.Errorf("volume snapshot %q not found", snapID)
	}
	return m.ImportTarBytes(idOrName, snap.data)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
