package events

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestWebhookBusDeliveryAndSignature(t *testing.T) {
	var mu sync.Mutex
	var gotSig string
	var gotBody []byte
	done := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotSig = r.Header.Get("X-CellBox-Signature")
		gotBody = b
		mu.Unlock()
		select {
		case done <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	bus := NewBus()
	sub := bus.Subscribe(srv.URL, "wh-secret", []string{"sandbox.created"})
	if len(bus.List()) != 1 {
		t.Fatalf("expected 1 subscription")
	}

	bus.Emit("sandbox.created", "cb-1", map[string]string{"profile": "coding"})

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for webhook delivery")
	}

	mu.Lock()
	mac := hmac.New(sha256.New, []byte("wh-secret"))
	_, _ = mac.Write(gotBody)
	expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if gotSig != expected {
		t.Fatalf("signature mismatch: got %q want %q", gotSig, expected)
	}
	mu.Unlock()

	if !bus.Unsubscribe(sub.ID) || len(bus.List()) != 0 {
		t.Fatalf("expected unsubscribe to remove subscription")
	}
}
