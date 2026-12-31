package store

import (
	"path/filepath"
	"testing"

	"cellbox/internal/audit"
	"cellbox/internal/volume"
)

func TestStoreSaveAndLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cellbox-state.json")
	st := New(p)

	loaded, err := st.Load()
	if err != nil || len(loaded.AuditEvents) != 0 {
		t.Fatalf("expected empty initial state, got %+v err=%v", loaded, err)
	}

	want := State{
		AuditEvents: []audit.Event{{Action: "sandbox.create", SandboxID: "cb-1", Status: "ok"}},
		Volumes:     []volume.Volume{{ID: "vol-1", Name: "data"}},
	}
	if err := st.Save(want); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	got, err := st.Load()
	if err != nil || len(got.AuditEvents) != 1 || got.AuditEvents[0].SandboxID != "cb-1" || len(got.Volumes) != 1 {
		t.Fatalf("Load mismatch: %+v err=%v", got, err)
	}
}
