package snapshot

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
)

const defaultChunkSize = 64 * 1024 // 64 KiB

// DedupStore stores content-addressed SHA-256 chunks so incremental snapshots
// only store blocks that changed.
type DedupStore struct {
	chunkSize int
	mu        sync.RWMutex
	chunks    map[string][]byte
}

// NewDedupStore creates a content-addressed block store.
func NewDedupStore(chunkSize int) *DedupStore {
	if chunkSize <= 0 {
		chunkSize = defaultChunkSize
	}
	return &DedupStore{
		chunkSize: chunkSize,
		chunks:    make(map[string][]byte),
	}
}

// Put splits data into fixed chunks, deduplicates by SHA-256, and returns the chunk manifest.
func (d *DedupStore) Put(data []byte) ([]string, int) {
	var manifest []string
	newBytes := 0
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := 0; i < len(data); i += d.chunkSize {
		end := i + d.chunkSize
		if end > len(data) {
			end = len(data)
		}
		blk := data[i:end]
		sum := sha256.Sum256(blk)
		key := hex.EncodeToString(sum[:])
		if _, exists := d.chunks[key]; !exists {
			cp := make([]byte, len(blk))
			copy(cp, blk)
			d.chunks[key] = cp
			newBytes += len(cp)
		}
		manifest = append(manifest, key)
	}
	return manifest, newBytes
}

// Get reconstructs the full byte slice from a chunk manifest.
func (d *DedupStore) Get(manifest []string) ([]byte, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	var buf bytes.Buffer
	for _, key := range manifest {
		blk, ok := d.chunks[key]
		if !ok {
			return nil, errors.New("missing chunk " + key)
		}
		buf.Write(blk)
	}
	return buf.Bytes(), nil
}
