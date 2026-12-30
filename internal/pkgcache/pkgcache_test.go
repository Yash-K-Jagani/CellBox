package pkgcache

import (
	"bytes"
	"testing"
)

func TestPackageCachePutGetStats(t *testing.T) {
	st := NewStore(t.TempDir())
	if _, err := st.Get("pip", "numpy-2.0.whl"); err != ErrCacheMiss {
		t.Fatalf("expected ErrCacheMiss, got %v", err)
	}
	payload := []byte("wheel-bytes-123")
	if err := st.Put("pip", "numpy-2.0.whl", payload); err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	got, err := st.Get("pip", "numpy-2.0.whl")
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("Get failed: err=%v got=%q", err, got)
	}
	stats := st.Stats()
	if stats.Entries != 1 || stats.Hits != 1 || stats.Misses != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}
