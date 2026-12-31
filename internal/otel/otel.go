package otel

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Span represents a lightweight OpenTelemetry-compatible trace span.
type Span struct {
	TraceID    string    `json:"trace_id"`
	SpanID     string    `json:"span_id"`
	ParentID   string    `json:"parent_id,omitempty"`
	Name       string    `json:"name"`
	Status     int       `json:"status"`
	StartTime  time.Time `json:"start_time"`
	DurationMS int64     `json:"duration_ms"`
}

// Recorder retains recent trace spans in a bounded thread-safe ring buffer.
type Recorder struct {
	mu    sync.RWMutex
	max   int
	spans []Span
}

// NewRecorder creates a span Recorder retaining up to maxSpans entries.
func NewRecorder(maxSpans int) *Recorder {
	if maxSpans <= 0 {
		maxSpans = 500
	}
	return &Recorder{max: maxSpans, spans: make([]Span, 0, maxSpans)}
}

func randHex(bytesLen int) string {
	b := make([]byte, bytesLen)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ParseOrCreateTraceparent parses an incoming W3C traceparent header or creates a new trace.
func ParseOrCreateTraceparent(header string) (traceID, parentSpanID, spanID, traceparent string) {
	spanID = randHex(8)
	parts := strings.Split(strings.TrimSpace(header), "-")
	if len(parts) == 4 && len(parts[1]) == 32 && len(parts[2]) == 16 {
		traceID = parts[1]
		parentSpanID = parts[2]
	} else {
		traceID = randHex(16)
	}
	traceparent = fmt.Sprintf("00-%s-%s-01", traceID, spanID)
	return
}

// Record stores a completed Span.
func (r *Recorder) Record(sp Span) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.spans) >= r.max {
		copy(r.spans, r.spans[1:])
		r.spans[len(r.spans)-1] = sp
		return
	}
	r.spans = append(r.spans, sp)
}

// Recent returns up to n most recent spans (newest first).
func (r *Recorder) Recent(n int) []Span {
	r.mu.RLock()
	defer r.mu.RUnlock()
	total := len(r.spans)
	if n <= 0 || n > total {
		n = total
	}
	out := make([]Span, 0, n)
	for i := total - 1; i >= total-n; i-- {
		out = append(out, r.spans[i])
	}
	return out
}
