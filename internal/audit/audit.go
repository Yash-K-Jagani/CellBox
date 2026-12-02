package audit

import (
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

// Record appends an audit event.
func (l *Logger) Record(ev Event) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.events) >= l.max {
		copy(l.events, l.events[1:])
		l.events[len(l.events)-1] = ev
		return
	}
	l.events = append(l.events, ev)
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
