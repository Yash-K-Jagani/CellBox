package events

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// Event is an outbound webhook payload emitted by CellBox.
type Event struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	SandboxID string    `json:"sandbox_id,omitempty"`
	Data      any       `json:"data,omitempty"`
}

// Subscription represents a registered webhook endpoint.
type Subscription struct {
	ID        string    `json:"id"`
	URL       string    `json:"url"`
	Secret    string    `json:"-"`
	Events    []string  `json:"events,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Bus manages webhook subscriptions and asynchronous HMAC-signed delivery.
type DeadLetter struct {
	SubscriptionID string    `json:"subscription_id"`
	URL            string    `json:"url"`
	LastError      string    `json:"last_error"`
	StatusCode     int       `json:"status_code,omitempty"`
	Attempts       int       `json:"attempts"`
	Payload        string    `json:"payload"`
	FailedAt       time.Time `json:"failed_at"`
}

type Bus struct {
	mu       sync.RWMutex
	subs     map[string]Subscription
	watchers map[int]chan Event
	dlq      []DeadLetter
	nextWID  int
	client   *http.Client
}

// NewBus creates a webhook event Bus.
func NewBus() *Bus {
	return &Bus{
		subs:     make(map[string]Subscription),
		watchers: make(map[int]chan Event),
		client:   &http.Client{Timeout: 5 * time.Second},
	}
}

// Watch subscribes a live in-process listener (e.g. WebSocket client) to all emitted events.
func (b *Bus) Watch() (<-chan Event, func()) {
	ch := make(chan Event, 64)
	b.mu.Lock()
	id := b.nextWID
	b.nextWID++
	b.watchers[id] = ch
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if c, ok := b.watchers[id]; ok {
			delete(b.watchers, id)
			close(c)
		}
		b.mu.Unlock()
	}
}

// Subscribe registers a webhook URL with an optional HMAC-SHA256 secret and event filter.
func (b *Bus) Subscribe(url, secret string, eventFilter []string) Subscription {
	sub := Subscription{
		ID:        newID("wh"),
		URL:       url,
		Secret:    secret,
		Events:    eventFilter,
		CreatedAt: time.Now(),
	}
	b.mu.Lock()
	b.subs[sub.ID] = sub
	b.mu.Unlock()
	return sub
}

// Unsubscribe removes a webhook subscription.
func (b *Bus) Unsubscribe(id string) bool {
	b.mu.Lock()
	_, ok := b.subs[id]
	if ok {
		delete(b.subs, id)
	}
	b.mu.Unlock()
	return ok
}

// List returns all active webhook subscriptions.
func (b *Bus) List() []Subscription {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]Subscription, 0, len(b.subs))
	for _, s := range b.subs {
		out = append(out, s)
	}
	return out
}

// Emit dispatches an event asynchronously to all matching subscribers.
func (b *Bus) Emit(eventType, sandboxID string, data any) {
	b.mu.RLock()
	hasSubs := len(b.subs) > 0
	hasWatchers := len(b.watchers) > 0
	if !hasSubs && !hasWatchers {
		b.mu.RUnlock()
		return
	}
	ev := Event{
		ID:        newID("evt"),
		Type:      eventType,
		Timestamp: time.Now().UTC(),
		SandboxID: sandboxID,
		Data:      data,
	}
	for _, wch := range b.watchers {
		select {
		case wch <- ev:
		default:
		}
	}
	if !hasSubs {
		b.mu.RUnlock()
		return
	}
	b.mu.RUnlock()
	b.mu.RLock()
	targets := make([]Subscription, 0, len(b.subs))
	for _, s := range b.subs {
		if matchesEvent(s.Events, eventType) {
			targets = append(targets, s)
		}
	}
	b.mu.RUnlock()

	if len(targets) == 0 {
		return
	}

	body, err := json.Marshal(ev)
	if err != nil {
		return
	}

	for _, sub := range targets {
		go b.deliver(sub, body)
	}
}

func (b *Bus) DLQ() []DeadLetter {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]DeadLetter, len(b.dlq))
	copy(out, b.dlq)
	return out
}

func (b *Bus) deliver(sub Subscription, body []byte) {
	var lastErr string
	var lastStatus int
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*100) * time.Millisecond)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.URL, bytes.NewReader(body))
		if err != nil {
			cancel()
			lastErr = err.Error()
			break
		}
		req.Header.Set("Content-Type", "application/json")
		if sub.Secret != "" {
			mac := hmac.New(sha256.New, []byte(sub.Secret))
			_, _ = mac.Write(body)
			req.Header.Set("X-CellBox-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		}
		resp, err := b.client.Do(req)
		cancel()
		if err == nil {
			lastStatus = resp.StatusCode
			_ = resp.Body.Close()
			if resp.StatusCode < 500 {
				return
			}
			lastErr = fmt.Sprintf("HTTP %d", resp.StatusCode)
		} else {
			lastErr = err.Error()
		}
	}
	b.mu.Lock()
	if len(b.dlq) >= 200 {
		b.dlq = b.dlq[1:]
	}
	b.dlq = append(b.dlq, DeadLetter{
		SubscriptionID: sub.ID,
		URL:            sub.URL,
		LastError:      lastErr,
		StatusCode:     lastStatus,
		Attempts:       3,
		Payload:        string(body),
		FailedAt:       time.Now().UTC(),
	})
	b.mu.Unlock()
}

func matchesEvent(filter []string, ev string) bool {
	if len(filter) == 0 {
		return true
	}
	for _, f := range filter {
		if f == "*" || f == ev {
			return true
		}
	}
	return false
}

func newID(prefix string) string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	return prefix + "-" + hex.EncodeToString(b[:])
}
