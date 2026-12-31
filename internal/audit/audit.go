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

// Logger is a bounded, thread-safe O(1) circular ring buffer of recent audit events.
type Logger struct {
	mu     sync.RWMutex
	max    int
	head   int // next write index
	count  int
	lastH  string
	events []Event
}

// NewLogger creates an audit Logger retaining up to maxEvents entries (default 500).
func NewLogger(maxEvents int) *Logger {
	if maxEvents <= 0 {
		maxEvents = 500
	}
	return &Logger{
		max:    maxEvents,
		events: make([]Event, maxEvents),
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

// Record appends an audit event in O(1) time and links its SHA-256 chain hash.
func (l *Logger) Record(ev Event) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	l.mu.Lock()
	ev.PrevHash = l.lastH
	ev.Hash = computeEventHash(ev)
	l.lastH = ev.Hash
	l.events[l.head] = ev
	l.head++
	if l.head == l.max {
		l.head = 0
	}
	if l.count < l.max {
		l.count++
	}
	l.mu.Unlock()
}

// VerifyChain checks that every retained audit event's SHA-256 link and hash match.
func (l *Logger) VerifyChain() (bool, int) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.count == 0 {
		return true, 0
	}
	start := (l.head - l.count + l.max) % l.max
	var prevHash string
	for i := 0; i < l.count; i++ {
		ev := l.events[(start+i)%l.max]
		if i > 0 && ev.PrevHash != prevHash {
			return false, l.count
		}
		if ev.Hash != computeEventHash(ev) {
			return false, l.count
		}
		prevHash = ev.Hash
	}
	return true, l.count
}

// ExportNDJSON serializes all retained audit events as newline-delimited JSON for SIEM ingestion.
func (l *Logger) ExportNDJSON() string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	var sb strings.Builder
	start := (l.head - l.count + l.max) % l.max
	for i := 0; i < l.count; i++ {
		if b, err := json.Marshal(l.events[(start+i)%l.max]); err == nil {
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
	if n <= 0 || n > l.count {
		n = l.count
	}
	out := make([]Event, 0, n)
	for i := 1; i <= n; i++ {
		idx := (l.head - i + l.max) % l.max
		out = append(out, l.events[idx])
	}
	return out
}
