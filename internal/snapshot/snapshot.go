package snapshot

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"cellbox/internal/sandbox"
)

var ErrSnapshotNotFound = errors.New("snapshot not found")

// Snapshot represents a compressed checkpoint of a sandbox's /workspace.
type Snapshot struct {
	ID        string    `json:"id"`
	SandboxID string    `json:"sandbox_id"`
	Label     string    `json:"label,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	SizeBytes int64     `json:"size_bytes"`
}

type storedSnapshot struct {
	meta Snapshot
	data []byte // used when storeDir == ""
	path string // used when storeDir != ""
}

// Manager creates and restores /workspace checkpoints.
type Manager struct {
	sbMgr    *sandbox.Manager
	storeDir string
	remote   RemoteStore
	mu       sync.RWMutex
	snaps    map[string]*storedSnapshot
}

// SetRemoteStore attaches an off-node RemoteStore (e.g. S3/MinIO) for cross-node snapshot replication.
func (m *Manager) SetRemoteStore(r RemoteStore) {
	m.mu.Lock()
	m.remote = r
	m.mu.Unlock()
}

// NewManager creates a snapshot Manager. If storeDir is empty, snapshots are kept in memory.
func NewManager(sbMgr *sandbox.Manager, storeDir string) *Manager {
	return &Manager{
		sbMgr:    sbMgr,
		storeDir: storeDir,
		snaps:    make(map[string]*storedSnapshot),
	}
}

// Create captures /workspace from the sandbox as a gzip-compressed tar snapshot.
func (m *Manager) Create(ctx context.Context, sandboxID, label string) (*Snapshot, error) {
	rc, err := m.sbMgr.ExportTar(ctx, sandboxID, sandbox.DefaultWorkspaceDir)
	if err != nil {
		return nil, fmt.Errorf("export workspace: %w", err)
	}
	defer rc.Close()

	var compressed bytes.Buffer
	gw, err := gzip.NewWriterLevel(&compressed, gzip.BestSpeed)
	if err != nil {
		return nil, fmt.Errorf("init gzip writer: %w", err)
	}
	if _, err := io.Copy(gw, rc); err != nil {
		_ = gw.Close()
		return nil, fmt.Errorf("compress snapshot: %w", err)
	}
	if err := gw.Close(); err != nil {
		return nil, fmt.Errorf("finalize snapshot compression: %w", err)
	}

	id := newSnapshotID()
	meta := Snapshot{
		ID:        id,
		SandboxID: sandboxID,
		Label:     label,
		CreatedAt: time.Now(),
		SizeBytes: int64(compressed.Len()),
	}

	entry := &storedSnapshot{meta: meta}
	if m.storeDir != "" {
		if err := os.MkdirAll(m.storeDir, 0o755); err != nil {
			return nil, fmt.Errorf("create snapshot dir: %w", err)
		}
		p := filepath.Join(m.storeDir, id+".tar.gz")
		if err := os.WriteFile(p, compressed.Bytes(), 0o600); err != nil {
			return nil, fmt.Errorf("write snapshot file: %w", err)
		}
		entry.path = p
	} else {
		entry.data = compressed.Bytes()
	}

	m.mu.Lock()
	m.snaps[id] = entry
	remote := m.remote
	m.mu.Unlock()

	if remote != nil {
		if err := remote.Put(ctx, id+".tar.gz", compressed.Bytes()); err != nil {
			return nil, fmt.Errorf("upload snapshot to remote store: %w", err)
		}
	}

	return &meta, nil
}

// Restore rolls back /workspace in the target sandbox to the given snapshot.
func (m *Manager) Restore(ctx context.Context, sandboxID, snapshotID string) error {
	m.mu.RLock()
	entry, ok := m.snaps[snapshotID]
	remote := m.remote
	m.mu.RUnlock()

	var raw []byte
	if ok {
		if entry.path != "" {
			b, err := os.ReadFile(entry.path)
			if err != nil {
				return fmt.Errorf("read snapshot file: %w", err)
			}
			raw = b
		} else {
			raw = entry.data
		}
	} else if remote != nil {
		b, err := remote.Get(ctx, snapshotID+".tar.gz")
		if err != nil {
			return fmt.Errorf("%w: %s", ErrSnapshotNotFound, snapshotID)
		}
		raw = b
	} else {
		return fmt.Errorf("%w: %s", ErrSnapshotNotFound, snapshotID)
	}

	gr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("open snapshot gzip: %w", err)
	}
	defer gr.Close()

	// Clear existing /workspace contents before extracting the snapshot.
	if clearer, ok := m.sbMgr.Driver().(interface {
		ClearWorkspace(context.Context, *sandbox.Sandbox) error
	}); ok {
		sb, err := m.sbMgr.Get(sandboxID)
		if err != nil {
			return err
		}
		if err := clearer.ClearWorkspace(ctx, sb); err != nil {
			return fmt.Errorf("clear workspace before restore: %w", err)
		}
	} else {
		res, err := m.sbMgr.Exec(ctx, sandboxID, sandbox.ExecRequest{
			Cmd:     []string{"/bin/sh", "-c", `rm -rf /workspace/* /workspace/.[!.]* /workspace/..?* 2>/dev/null || true`},
			WorkDir: "/",
		})
		if err != nil {
			return fmt.Errorf("clear workspace before restore: %w", err)
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("clear workspace exited %d: %s", res.ExitCode, res.Stderr)
		}
	}

	// CopyFromContainer("/workspace") archives entries under "workspace/", so extract at "/".
	if err := m.sbMgr.ImportTar(ctx, sandboxID, "/", gr); err != nil {
		return fmt.Errorf("import snapshot tar: %w", err)
	}
	return nil
}

// Fork captures the source sandbox's /workspace and clones it into `count` new sandboxes.
func (m *Manager) Fork(ctx context.Context, sourceID string, count int, cfg sandbox.SandboxConfig) ([]*sandbox.Sandbox, error) {
	if count <= 0 {
		count = 1
	}
	if count > 16 {
		return nil, fmt.Errorf("%w: fork count %d exceeds max 16", sandbox.ErrInvalidRequest, count)
	}

	src, err := m.sbMgr.Get(sourceID)
	if err != nil {
		return nil, err
	}
	if cfg.Profile == "" {
		cfg.Profile = src.Profile
	}
	if cfg.Image == "" {
		cfg.Image = src.Image
	}

	snap, err := m.Create(ctx, sourceID, "fork-base")
	if err != nil {
		return nil, fmt.Errorf("snapshot source for fork: %w", err)
	}

	forks := make([]*sandbox.Sandbox, count)
	errs := make([]error, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			forkCfg := cfg
			forkCfg.ID = ""
			sb, err := m.sbMgr.Create(ctx, forkCfg)
			if err != nil {
				errs[idx] = fmt.Errorf("create fork %d: %w", idx, err)
				return
			}
			if err := m.Restore(ctx, sb.ID, snap.ID); err != nil {
				_ = m.sbMgr.Destroy(context.Background(), sb.ID)
				errs[idx] = fmt.Errorf("restore fork %d: %w", idx, err)
				return
			}
			forks[idx] = sb
		}(i)
	}
	wg.Wait()

	for _, err := range errs {
		if err != nil {
			for _, f := range forks {
				if f != nil {
					_ = m.sbMgr.Destroy(context.Background(), f.ID)
				}
			}
			return nil, err
		}
	}
	return forks, nil
}

// List returns all snapshots, optionally filtered by sandboxID (empty returns all).
func (m *Manager) List(sandboxID string) []Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Snapshot, 0, len(m.snaps))
	for _, s := range m.snaps {
		if sandboxID == "" || s.meta.SandboxID == sandboxID {
			out = append(out, s.meta)
		}
	}
	return out
}

// Delete removes a snapshot.
func (m *Manager) Delete(snapshotID string) error {
	m.mu.Lock()
	entry, ok := m.snaps[snapshotID]
	if ok {
		delete(m.snaps, snapshotID)
	}
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrSnapshotNotFound, snapshotID)
	}
	if entry.path != "" {
		_ = os.Remove(entry.path)
	}
	return nil
}

// GC removes snapshots older than maxAge and returns the number removed.
func (m *Manager) GC(maxAge time.Duration) int {
	if maxAge <= 0 {
		return 0
	}
	cutoff := time.Now().Add(-maxAge)
	m.mu.Lock()
	var paths []string
	for id, e := range m.snaps {
		if e.meta.CreatedAt.Before(cutoff) {
			delete(m.snaps, id)
			if e.path != "" {
				paths = append(paths, e.path)
			}
		}
	}
	m.mu.Unlock()
	for _, p := range paths {
		_ = os.Remove(p)
	}
	return len(paths)
}

func newSnapshotID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("snap-%d", time.Now().UnixNano())
	}
	return "snap-" + hex.EncodeToString(b[:])
}
