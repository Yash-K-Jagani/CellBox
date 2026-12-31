package pkgcache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var ErrCacheMiss = errors.New("package cache miss")

// Stats reports package cache hits, misses, and stored entries.
type Stats struct {
	Dir     string `json:"dir"`
	Entries int    `json:"entries"`
	Hits    int64  `json:"hits"`
	Misses  int64  `json:"misses"`
}

// Store provides a shared disk-backed package artifact cache across sandboxes.
type Store struct {
	dir    string
	mu     sync.RWMutex
	hits   atomic.Int64
	misses atomic.Int64
}

// NewStore creates a package cache store in dir (defaults to TempDir/cellbox-pkgcache).
func NewStore(dir string) *Store {
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "cellbox-pkgcache")
	}
	_ = os.MkdirAll(dir, 0o755)
	return &Store{dir: dir}
}

func (s *Store) keyPath(ecosystem, key string) string {
	eco := strings.ToLower(strings.TrimSpace(ecosystem))
	sum := sha256.Sum256([]byte(eco + "\x00" + key))
	return filepath.Join(s.dir, eco+"_"+hex.EncodeToString(sum[:16])+".bin")
}

// Put stores a package artifact in the shared cache.
func (s *Store) Put(ecosystem, key string, data []byte) error {
	if ecosystem == "" || key == "" {
		return errors.New("ecosystem and key are required")
	}
	p := s.keyPath(ecosystem, key)
	s.mu.Lock()
	defer s.mu.Unlock()
	return os.WriteFile(p, data, 0o644)
}

// Get retrieves a cached package artifact.
func (s *Store) Get(ecosystem, key string) ([]byte, error) {
	p := s.keyPath(ecosystem, key)
	s.mu.RLock()
	data, err := os.ReadFile(p)
	s.mu.RUnlock()
	if err != nil {
		s.misses.Add(1)
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrCacheMiss
		}
		return nil, err
	}
	s.hits.Add(1)
	return data, nil
}

// Stats returns cache hit/miss counts and total entries.
func (s *Store) Stats() Stats {
	entries, _ := os.ReadDir(s.dir)
	return Stats{
		Dir:     s.dir,
		Entries: len(entries),
		Hits:    s.hits.Load(),
		Misses:  s.misses.Load(),
	}
}

// GC removes cached package artifacts older than maxAge and returns the number removed.
func (s *Store) GC(maxAge time.Duration) int {
	if maxAge <= 0 {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0
	}
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			if os.Remove(filepath.Join(s.dir, e.Name())) == nil {
				removed++
			}
		}
	}
	return removed
}

// FetchThrough returns cached artifact bytes on hit, or fetches from upstreamURL, caches, and returns them.
func (s *Store) FetchThrough(ctx context.Context, ecosystem, key, upstreamURL string) ([]byte, bool, error) {
	if data, err := s.Get(ecosystem, key); err == nil {
		return data, true, nil
	}
	if upstreamURL == "" {
		return nil, false, ErrCacheMiss
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, upstreamURL, nil)
	if err != nil {
		return nil, false, err
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, false, fmt.Errorf("upstream returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024*1024))
	if err != nil {
		return nil, false, err
	}
	_ = s.Put(ecosystem, key, data)
	return data, false, nil
}
