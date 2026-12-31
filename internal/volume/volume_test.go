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

	if err := mgr.SetQuota(v.ID, 1024); err != nil {
		t.Fatalf("SetQuota failed: %v", err)
	}
	used, err := mgr.UsageBytes(v.ID)
	if err != nil || used != int64(len("persisted")) {
		t.Fatalf("UsageBytes unexpected: %d err=%v", used, err)
	}

	tarBytes, err := mgr.ExportTarBytes(v.ID)
	if err != nil || len(tarBytes) == 0 {
		t.Fatalf("ExportTarBytes failed: %v", err)
	}
	v2, _ := mgr.Create("project-cache-restored")
	if err := mgr.ImportTarBytes(v2.ID, tarBytes); err != nil {
		t.Fatalf("ImportTarBytes failed: %v", err)
	}
	restored, err := os.ReadFile(filepath.Join(v2.HostPath, "data.txt"))
	if err != nil || string(restored) != "persisted" {
		t.Fatalf("restored data mismatch: %q err=%v", restored, err)
	}

	vsnap, err := mgr.CreateSnapshot(v.ID, "v1")
	if err != nil || vsnap.SizeBytes == 0 {
		t.Fatalf("CreateSnapshot failed: %v", err)
	}
	_ = os.WriteFile(testFile, []byte("overwritten"), 0o644)
	if err := mgr.RestoreSnapshot(v.ID, vsnap.ID); err != nil {
		t.Fatalf("RestoreSnapshot failed: %v", err)
	}
	after, _ := os.ReadFile(testFile)
	if string(after) != "persisted" {
		t.Fatalf("expected restored content 'persisted', got %q", after)
	}
	_ = mgr.Delete(v2.Name)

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
