package telemetry

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Span captures a lightweight OpenTelemetry-compatible execution span.
type Span struct {
	TraceID    string            `json:"trace_id"`
	SpanID     string            `json:"span_id"`
	ParentID   string            `json:"parent_id,omitempty"`
	Name       string            `json:"name"`
	StartTime  time.Time         `json:"start_time"`
	DurationMS int64             `json:"duration_ms"`
	Attributes map[string]string `json:"attributes,omitempty"`
}

// Collector stores recent spans in a bounded ring buffer.
type Collector struct {
	mu    sync.RWMutex
	max   int
	spans []Span
}

// NewCollector creates a span Collector retaining up to maxSpans entries.
func NewCollector(maxSpans int) *Collector {
	if maxSpans <= 0 {
		maxSpans = 500
	}
	return &Collector{max: maxSpans}
}

// ParseTraceparent parses a W3C traceparent header (`00-<32hex>-<16hex>-<2hex>`).
func ParseTraceparent(hdr string) (traceID, parentSpanID string, ok bool) {
	parts := strings.Split(strings.TrimSpace(hdr), "-")
	if len(parts) != 4 || len(parts[1]) != 32 || len(parts[2]) != 16 {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// NewID generates a hex ID with n random bytes.
func NewID(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// FormatTraceparent formats a W3C traceparent header value.
func FormatTraceparent(traceID, spanID string) string {
	return fmt.Sprintf("00-%s-%s-01", traceID, spanID)
}

// Record stores a completed Span.
func (c *Collector) Record(sp Span) {
	if sp.TraceID == "" {
		sp.TraceID = NewID(16)
	}
	if sp.SpanID == "" {
		sp.SpanID = NewID(8)
	}
	if sp.StartTime.IsZero() {
		sp.StartTime = time.Now().UTC()
	}
	c.mu.Lock()
	if len(c.spans) >= c.max {
		c.spans = c.spans[1:]
	}
	c.spans = append(c.spans, sp)
	c.mu.Unlock()
}

// Recent returns up to n most recent spans (newest first).
func (c *Collector) Recent(n int) []Span {
	c.mu.RLock()
	defer c.mu.RUnlock()
	total := len(c.spans)
	if n <= 0 || n > total {
		n = total
	}
	out := make([]Span, 0, n)
	for i := total - 1; i >= total-n; i-- {
		out = append(out, c.spans[i])
	}
	return out
}
