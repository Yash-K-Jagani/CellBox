package pkgcache

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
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
	if removed := st.GC(time.Hour); removed != 0 {
		t.Fatalf("expected 0 removed for 1h GC, got %d", removed)
	}
	if removed := st.GC(time.Nanosecond); removed != 1 {
		t.Fatalf("expected 1 removed for 1ns GC, got %d", removed)
	}

	calls := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte("pkg-tarball-v1"))
	}))
	defer up.Close()

	d1, hit1, err := st.FetchThrough(context.Background(), "npm", "lodash-4.17.21.tgz", up.URL)
	if err != nil || hit1 || string(d1) != "pkg-tarball-v1" {
		t.Fatalf("FetchThrough miss failed: err=%v hit=%v data=%q", err, hit1, d1)
	}
	d2, hit2, err := st.FetchThrough(context.Background(), "npm", "lodash-4.17.21.tgz", up.URL)
	if err != nil || !hit2 || string(d2) != "pkg-tarball-v1" || calls != 1 {
		t.Fatalf("FetchThrough hit failed: err=%v hit=%v calls=%d", err, hit2, calls)
	}
}
