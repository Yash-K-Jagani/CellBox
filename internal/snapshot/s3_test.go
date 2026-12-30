package snapshot

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestS3StorePutAndGetWithSigV4(t *testing.T) {
	var mu sync.Mutex
	objects := make(map[string][]byte)
	var gotAuth string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		gotAuth = r.Header.Get("Authorization")
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			objects[r.URL.Path] = b
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			b, ok := objects[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(b)
		}
	}))
	defer srv.Close()

	s3 := NewS3Store(srv.URL, "cellbox-snaps", "us-east-1", "AKIAEXAMPLE", "secret123")
	ctx := context.Background()
	if err := s3.Put(ctx, "snap-1.tar.gz", []byte("tar-gz-bytes")); err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256 ") {
		t.Fatalf("expected SigV4 Authorization header, got %q", gotAuth)
	}
	got, err := s3.Get(ctx, "snap-1.tar.gz")
	if err != nil || string(got) != "tar-gz-bytes" {
		t.Fatalf("Get mismatch: %q err=%v", string(got), err)
	}
}
