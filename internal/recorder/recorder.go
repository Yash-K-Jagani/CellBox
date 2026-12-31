package recorder

import (
	"sync"
	"time"
)

const maxFramesPerSandbox = 500

// Frame represents a single recorded agent action inside a sandbox.
type Frame struct {
	Seq        int            `json:"seq"`
	Timestamp  time.Time      `json:"timestamp"`
	Kind       string         `json:"kind"` // exec, file_write, code_run
	SnapshotID string         `json:"snapshot_id,omitempty"`
	Input      map[string]any `json:"input,omitempty"`
	Output     map[string]any `json:"output,omitempty"`
	DurationMS int64          `json:"duration_ms"`
}

// Recorder stores per-sandbox action timelines for time-travel replay.
type Recorder struct {
	mu       sync.RWMutex
	sessions map[string][]Frame
	nextSeq  map[string]int
}

// NewRecorder creates a new in-memory session recorder.
func NewRecorder() *Recorder {
	return &Recorder{
		sessions: make(map[string][]Frame),
		nextSeq:  make(map[string]int),
	}
}

// Record appends a frame to the sandbox's session timeline.
func (r *Recorder) Record(sandboxID string, f Frame) {
	if sandboxID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextSeq[sandboxID]++
	f.Seq = r.nextSeq[sandboxID]
	if f.Timestamp.IsZero() {
		f.Timestamp = time.Now().UTC()
	}
	frames := r.sessions[sandboxID]
	if len(frames) >= maxFramesPerSandbox {
		copy(frames, frames[1:])
		frames[len(frames)-1] = f
	} else {
		frames = append(frames, f)
	}
	r.sessions[sandboxID] = frames
}

// Get returns a copy of all recorded frames for a sandbox.
func (r *Recorder) Get(sandboxID string) []Frame {
	r.mu.RLock()
	defer r.mu.RUnlock()
	src := r.sessions[sandboxID]
	if len(src) == 0 {
		return nil
	}
	out := make([]Frame, len(src))
	copy(out, src)
	return out
}

// GetFrame returns a single frame by sequence number.
func (r *Recorder) GetFrame(sandboxID string, seq int) (Frame, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, f := range r.sessions[sandboxID] {
		if f.Seq == seq {
			return f, true
		}
	}
	return Frame{}, false
}

// Clear removes all recorded frames for a sandbox.
func (r *Recorder) Clear(sandboxID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sessions, sandboxID)
	delete(r.nextSeq, sandboxID)
}
