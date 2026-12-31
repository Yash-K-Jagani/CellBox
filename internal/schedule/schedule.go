package schedule

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"cellbox/internal/interpreter"
	"cellbox/internal/sandbox"
)

var ErrJobNotFound = errors.New("scheduled job not found")

// Job defines a recurring sandbox command or code execution job.
type Job struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	IntervalSec int       `json:"interval_sec"`
	Spec        string    `json:"spec,omitempty"`
	Shell       string    `json:"shell,omitempty"`
	Language    string    `json:"language,omitempty"`
	Code        string    `json:"code,omitempty"`
	LastRunAt   time.Time `json:"last_run_at,omitempty"`
	LastStatus  string    `json:"last_status,omitempty"`
	LastOutput  string    `json:"last_output,omitempty"`
	RunCount    int       `json:"run_count"`
	CreatedAt   time.Time `json:"created_at"`
}

// Manager schedules and runs recurring sandbox jobs.
type Manager struct {
	mgr    *sandbox.Manager
	interp *interpreter.Runner
	mu     sync.RWMutex
	jobs   map[string]*Job
}

// NewManager creates a schedule Manager.
func NewManager(mgr *sandbox.Manager, interp *interpreter.Runner) *Manager {
	return &Manager{
		mgr:    mgr,
		interp: interp,
		jobs:   make(map[string]*Job),
	}
}

// Create registers a scheduled job.
func (m *Manager) Create(j Job) (*Job, error) {
	if j.IntervalSec <= 0 {
		j.IntervalSec = 60
	}
	if j.Shell == "" && (j.Language == "" || j.Code == "") {
		return nil, errors.New("shell or language+code is required")
	}
	if j.ID == "" {
		var b [4]byte
		_, _ = rand.Read(b[:])
		j.ID = "job-" + hex.EncodeToString(b[:])
	}
	j.CreatedAt = time.Now().UTC()
	m.mu.Lock()
	m.jobs[j.ID] = &j
	m.mu.Unlock()
	return &j, nil
}

// List returns all scheduled jobs.
func (m *Manager) List() []Job {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Job, 0, len(m.jobs))
	for _, j := range m.jobs {
		out = append(out, *j)
	}
	return out
}

// Delete removes a scheduled job.
func (m *Manager) Delete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.jobs[id]; !ok {
		return ErrJobNotFound
	}
	delete(m.jobs, id)
	return nil
}

// Trigger executes a scheduled job immediately and updates its status/output.
func (m *Manager) Trigger(ctx context.Context, id string) (*Job, error) {
	m.mu.RLock()
	j, ok := m.jobs[id]
	if !ok {
		m.mu.RUnlock()
		return nil, ErrJobNotFound
	}
	jobCopy := *j
	m.mu.RUnlock()

	var status, out string
	if jobCopy.Language != "" && jobCopy.Code != "" && m.interp != nil {
		res, err := m.interp.Run(ctx, interpreter.CodeRequest{Language: jobCopy.Language, Code: jobCopy.Code})
		if err != nil {
			status = "error: " + err.Error()
		} else {
			status = fmt.Sprintf("exit=%d", res.ExitCode)
			out = res.Stdout
		}
	} else {
		sb, err := m.mgr.Create(ctx, sandbox.SandboxConfig{Spec: jobCopy.Spec})
		if err != nil {
			status = "error: " + err.Error()
		} else {
			ex, exErr := m.mgr.Exec(ctx, sb.ID, sandbox.ExecRequest{Shell: jobCopy.Shell})
			_ = m.mgr.Destroy(context.Background(), sb.ID)
			if exErr != nil {
				status = "error: " + exErr.Error()
			} else {
				status = fmt.Sprintf("exit=%d", ex.ExitCode)
				out = ex.Stdout
			}
		}
	}

	m.mu.Lock()
	if cur, exists := m.jobs[id]; exists {
		cur.LastRunAt = time.Now().UTC()
		cur.LastStatus = status
		cur.LastOutput = out
		cur.RunCount++
		jobCopy = *cur
	}
	m.mu.Unlock()
	return &jobCopy, nil
}

// Start runs a background scheduler loop until ctx is canceled.
func (m *Manager) Start(ctx context.Context, tickInterval time.Duration) {
	if tickInterval <= 0 {
		tickInterval = time.Second
	}
	ticker := time.NewTicker(tickInterval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				var due []string
				m.mu.RLock()
				for id, j := range m.jobs {
					if j.LastRunAt.IsZero() || now.Sub(j.LastRunAt) >= time.Duration(j.IntervalSec)*time.Second {
						due = append(due, id)
					}
				}
				m.mu.RUnlock()
				for _, id := range due {
					_, _ = m.Trigger(ctx, id)
				}
			}
		}
	}()
}
