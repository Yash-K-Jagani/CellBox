package audit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Event records a security-relevant or lifecycle action in CellBox.
type Event struct {
	Timestamp  time.Time `json:"timestamp"`
	Action     string    `json:"action"`
	SandboxID  string    `json:"sandbox_id,omitempty"`
	Detail     string    `json:"detail,omitempty"`
	Status     string    `json:"status"`
	DurationMS int64     `json:"duration_ms,omitempty"`
	PrevHash   string    `json:"prev_hash,omitempty"`
	Hash       string    `json:"hash,omitempty"`
}

// Logger is a bounded, thread-safe in-memory ring buffer of recent audit events.
type Logger struct {
	mu     sync.RWMutex
	max    int
	events []Event
}

// NewLogger creates an audit Logger retaining up to maxEvents entries (default 500).
func NewLogger(maxEvents int) *Logger {
	if maxEvents <= 0 {
		maxEvents = 500
	}
	return &Logger{
		max:    maxEvents,
		events: make([]Event, 0, maxEvents),
	}
}

func computeEventHash(ev Event) string {
	var stack [256]byte
	buf := stack[:0]
	buf = ev.Timestamp.UTC().AppendFormat(buf, time.RFC3339Nano)
	buf = append(buf, '|')
	buf = append(buf, ev.Action...)
	buf = append(buf, '|')
	buf = append(buf, ev.SandboxID...)
	buf = append(buf, '|')
	buf = append(buf, ev.Detail...)
	buf = append(buf, '|')
	buf = append(buf, ev.Status...)
	buf = append(buf, '|')
	buf = strconv.AppendInt(buf, ev.DurationMS, 10)
	buf = append(buf, '|')
	buf = append(buf, ev.PrevHash...)
	sum := sha256.Sum256(buf)
	var out [64]byte
	hex.Encode(out[:], sum[:])
	return string(out[:])
}

// Record appends an audit event and links its SHA-256 chain hash.
func (l *Logger) Record(ev Event) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.events) > 0 {
		ev.PrevHash = l.events[len(l.events)-1].Hash
	}
	ev.Hash = computeEventHash(ev)
	if len(l.events) >= l.max {
		copy(l.events, l.events[1:])
		l.events[len(l.events)-1] = ev
		return
	}
	l.events = append(l.events, ev)
}

// VerifyChain checks that every retained audit event's SHA-256 link and hash match.
func (l *Logger) VerifyChain() (bool, int) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	for i, ev := range l.events {
		if i > 0 && ev.PrevHash != l.events[i-1].Hash {
			return false, len(l.events)
		}
		if ev.Hash != computeEventHash(ev) {
			return false, len(l.events)
		}
	}
	return true, len(l.events)
}

// ExportNDJSON serializes all retained audit events as newline-delimited JSON for SIEM ingestion.
func (l *Logger) ExportNDJSON() string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	var sb strings.Builder
	for _, ev := range l.events {
		if b, err := json.Marshal(ev); err == nil {
			sb.Write(b)
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

// Recent returns the most recent n events (newest first).
func (l *Logger) Recent(n int) []Event {
	l.mu.RLock()
	defer l.mu.RUnlock()
	total := len(l.events)
	if n <= 0 || n > total {
		n = total
	}
	out := make([]Event, 0, n)
	for i := total - 1; i >= total-n; i-- {
		out = append(out, l.events[i])
	}
	return out
}
