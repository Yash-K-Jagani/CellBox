package snapshot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

var ErrTemplateNotFound = errors.New("template not found")

// Template is a named reusable /workspace snapshot for fast pre-baked environments.
type Template struct {
	Name       string    `json:"name"`
	SnapshotID string    `json:"snapshot_id"`
	SizeBytes  int64     `json:"size_bytes"`
	CreatedAt  time.Time `json:"created_at"`
}

// TemplateStore maps named templates to snapshots.
type TemplateStore struct {
	snaps     *Manager
	mu        sync.RWMutex
	templates map[string]Template
}

// NewTemplateStore creates a TemplateStore backed by a snapshot Manager.
func NewTemplateStore(snaps *Manager) *TemplateStore {
	return &TemplateStore{
		snaps:     snaps,
		templates: make(map[string]Template),
	}
}

// Save captures a sandbox's /workspace as a named reusable template.
func (ts *TemplateStore) Save(ctx context.Context, sandboxID, name string) (*Template, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("template name is required")
	}
	snap, err := ts.snaps.Create(ctx, sandboxID, "template:"+name)
	if err != nil {
		return nil, err
	}
	tpl := Template{
		Name:       name,
		SnapshotID: snap.ID,
		SizeBytes:  snap.SizeBytes,
		CreatedAt:  snap.CreatedAt,
	}
	ts.mu.Lock()
	ts.templates[name] = tpl
	ts.mu.Unlock()
	return &tpl, nil
}

// Apply restores a named template into a target sandbox.
func (ts *TemplateStore) Apply(ctx context.Context, sandboxID, name string) error {
	ts.mu.RLock()
	tpl, ok := ts.templates[name]
	ts.mu.RUnlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrTemplateNotFound, name)
	}
	return ts.snaps.Restore(ctx, sandboxID, tpl.SnapshotID)
}

// List returns all saved templates.
func (ts *TemplateStore) List() []Template {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	out := make([]Template, 0, len(ts.templates))
	for _, t := range ts.templates {
		out = append(out, t)
	}
	return out
}
