package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"cellbox/internal/audit"
	"cellbox/internal/policy"
	"cellbox/internal/volume"
)

// State represents persisted CellBox daemon metadata.
type State struct {
	AuditEvents []audit.Event   `json:"audit_events,omitempty"`
	Volumes     []volume.Volume `json:"volumes,omitempty"`
	Policy      *policy.Policy  `json:"policy,omitempty"`
}

// Store persists CellBox state atomically to a JSON file on disk.
type Store struct {
	mu   sync.Mutex
	path string
}

// New creates a Store at the given file path.
func New(path string) *Store {
	return &Store{path: path}
}

// Load reads persisted state from disk. Returns empty State if the file does not exist.
func (s *Store) Load() (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var st State
	data, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if len(data) == 0 {
		return st, nil
	}
	err = json.Unmarshal(data, &st)
	return st, err
}

// Save atomically writes state to disk via a temp file + rename.
func (s *Store) Save(st State) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
