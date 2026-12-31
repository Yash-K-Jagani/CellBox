package otel

import (
	"encoding/hex"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var traceCounter atomic.Uint64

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

func writeHex64(dst []byte, v uint64) {
	const hexDigits = "0123456789abcdef"
	for i := 15; i >= 0; i-- {
		dst[i] = hexDigits[v&0x0f]
		v >>= 4
	}
}

// ParseOrCreateTraceparent parses an incoming W3C traceparent header or creates a new trace with minimal allocations.
func ParseOrCreateTraceparent(header string) (traceID, parentSpanID, spanID, traceparent string) {
	var buf [55]byte
	buf[0] = '0'
	buf[1] = '0'
	buf[2] = '-'
	buf[35] = '-'
	buf[52] = '-'
	buf[53] = '0'
	buf[54] = '1'

	sVal := traceCounter.Add(1)
	// Mix counter with splitmix64 for well-distributed span/trace IDs with zero syscalls.
	z := sVal + 0x9e3779b97f4a7c15
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	spanNum := z ^ (z >> 31)
	writeHex64(buf[36:52], spanNum)

	if len(header) == 55 && header[0] == '0' && header[1] == '0' && header[2] == '-' && header[35] == '-' && header[52] == '-' {
		copy(buf[3:35], header[3:35])
		parentSpanID = header[36:52]
	} else if len(header) > 0 {
		parts := strings.Split(strings.TrimSpace(header), "-")
		if len(parts) == 4 && len(parts[1]) == 32 && len(parts[2]) == 16 {
			copy(buf[3:35], parts[1])
			parentSpanID = parts[2]
		} else {
			tHi := uint64(time.Now().UnixNano())
			writeHex64(buf[3:19], tHi)
			writeHex64(buf[19:35], spanNum^0x517cc1b727220a95)
		}
	} else {
		tHi := uint64(time.Now().UnixNano())
		writeHex64(buf[3:19], tHi)
		writeHex64(buf[19:35], spanNum^0x517cc1b727220a95)
	}
	traceparent = string(buf[:])
	traceID = traceparent[3:35]
	spanID = traceparent[36:52]
	return
}

// Keep hex import referenced cleanly if needed elsewhere.
var _ = hex.EncodeToString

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
