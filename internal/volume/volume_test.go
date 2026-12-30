package volume

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestVolumeManagerLifecycle(t *testing.T) {
	mgr := NewManager(t.TempDir())
	v, err := mgr.Create("project-cache")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if _, err := os.Stat(v.HostPath); err != nil {
		t.Fatalf("expected volume dir to exist: %v", err)
	}
	if _, err := mgr.Create("project-cache"); !errors.Is(err, ErrVolumeExists) {
		t.Fatalf("expected ErrVolumeExists, got %v", err)
	}

	got, err := mgr.Get(v.ID)
	if err != nil || got.Name != "project-cache" {
		t.Fatalf("Get by ID failed: %+v err=%v", got, err)
	}

	testFile := filepath.Join(v.HostPath, "data.txt")
	_ = os.WriteFile(testFile, []byte("persisted"), 0o644)

	if len(mgr.List()) != 1 {
		t.Fatalf("expected 1 volume")
	}
	if err := mgr.Delete(v.Name); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if len(mgr.List()) != 0 {
		t.Fatalf("expected 0 volumes after delete")
	}
}
