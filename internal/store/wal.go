package store

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// WALRecord is a single append-only mutation record persisted to disk.
type WALRecord struct {
	Timestamp time.Time `json:"ts"`
	Kind      string    `json:"kind"`
	Key       string    `json:"key"`
	Payload   string    `json:"payload,omitempty"`
}

// WAL provides crash-safe append-only JSONL durability with compaction.
type WAL struct {
	mu   sync.Mutex
	path string
}

// NewWAL creates a write-ahead log at path.
func NewWAL(path string) *WAL {
	return &WAL{path: path}
}

// Append writes and fsyncs a single WALRecord.
func (w *WAL) Append(rec WALRecord) error {
	if rec.Timestamp.IsZero() {
		rec.Timestamp = time.Now().UTC()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(w.path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if _, err := f.Write(b); err != nil {
		return err
	}
	return f.Sync()
}

// Replay reads all valid records from the WAL (skipping any truncated trailing line).
func (w *WAL) Replay() ([]WALRecord, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f, err := os.Open(w.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []WALRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var rec WALRecord
		if json.Unmarshal(sc.Bytes(), &rec) == nil {
			out = append(out, rec)
		}
	}
	return out, sc.Err()
}

// Compact keeps only the latest record per kind+key, atomically replacing the WAL file.
func (w *WAL) Compact() (int, error) {
	recs, err := w.Replay()
	if err != nil {
		return 0, err
	}
	latest := make(map[string]WALRecord, len(recs))
	var order []string
	for _, r := range recs {
		k := r.Kind + "\x00" + r.Key
		if _, ok := latest[k]; !ok {
			order = append(order, k)
		}
		latest[k] = r
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	tmp := w.path + ".compact"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	for _, k := range order {
		b, _ := json.Marshal(latest[k])
		_, _ = f.Write(append(b, '\n'))
	}
	_ = f.Sync()
	_ = f.Close()
	if err := os.Rename(tmp, w.path); err != nil {
		return 0, err
	}
	return len(order), nil
}
