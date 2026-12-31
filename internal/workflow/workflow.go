package workflow

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"cellbox/internal/interpreter"
	"cellbox/internal/sandbox"
)

// Step defines one unit of work in a multi-sandbox DAG workflow.
type Step struct {
	ID         string   `json:"id"`
	DependsOn  []string `json:"depends_on,omitempty"`
	Spec       string   `json:"spec,omitempty"`
	Shell      string   `json:"shell,omitempty"`
	Language   string   `json:"language,omitempty"`
	Code       string   `json:"code,omitempty"`
	TimeoutSec float64  `json:"timeout_sec,omitempty"`
}

// Workflow defines a DAG of steps to execute across sandboxes.
type Workflow struct {
	Name  string `json:"name"`
	Steps []Step `json:"steps"`
}

// StepResult captures the execution outcome of a single workflow step.
type StepResult struct {
	ID         string `json:"id"`
	SandboxID  string `json:"sandbox_id,omitempty"`
	ExitCode   int    `json:"exit_code"`
	Stdout     string `json:"stdout,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	Skipped    bool   `json:"skipped,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Report aggregates the full workflow run.
type Report struct {
	Name       string                `json:"name"`
	Total      int                   `json:"total"`
	Succeeded  int                   `json:"succeeded"`
	Failed     int                   `json:"failed"`
	Skipped    int                   `json:"skipped"`
	DurationMS int64                 `json:"duration_ms"`
	Results    map[string]StepResult `json:"results"`
}

// Runner executes DAG workflows across CellBox sandboxes.
type Runner struct {
	mgr    *sandbox.Manager
	interp *interpreter.Runner
}

// NewRunner creates a Workflow Runner.
func NewRunner(mgr *sandbox.Manager, interp *interpreter.Runner) *Runner {
	return &Runner{mgr: mgr, interp: interp}
}

// Run validates the DAG and executes ready steps in parallel waves.
func (r *Runner) Run(ctx context.Context, wf Workflow) (*Report, error) {
	if len(wf.Steps) == 0 {
		return nil, errors.New("workflow must contain at least one step")
	}
	byID := make(map[string]Step, len(wf.Steps))
	for _, st := range wf.Steps {
		if st.ID == "" {
			return nil, errors.New("every workflow step must have an id")
		}
		if _, dup := byID[st.ID]; dup {
			return nil, fmt.Errorf("duplicate step id %q", st.ID)
		}
		byID[st.ID] = st
	}
	for _, st := range wf.Steps {
		for _, dep := range st.DependsOn {
			if _, ok := byID[dep]; !ok {
				return nil, fmt.Errorf("step %q depends on unknown step %q", st.ID, dep)
			}
		}
	}

	start := time.Now()
	done := make(map[string]StepResult, len(wf.Steps))
	var mu sync.Mutex

	for len(done) < len(wf.Steps) {
		var ready []Step
		for _, st := range wf.Steps {
			if _, already := done[st.ID]; already {
				continue
			}
			allDepsDone := true
			for _, dep := range st.DependsOn {
				if _, ok := done[dep]; !ok {
					allDepsDone = false
					break
				}
			}
			if allDepsDone {
				ready = append(ready, st)
			}
		}
		if len(ready) == 0 {
			return nil, errors.New("workflow contains a dependency cycle")
		}

		var wg sync.WaitGroup
		for _, st := range ready {
			wg.Add(1)
			go func(step Step) {
				defer wg.Done()
				depFailed := false
				mu.Lock()
				for _, dep := range step.DependsOn {
					dr := done[dep]
					if dr.Skipped || dr.Error != "" || dr.ExitCode != 0 {
						depFailed = true
						break
					}
				}
				mu.Unlock()

				if depFailed {
					mu.Lock()
					done[step.ID] = StepResult{ID: step.ID, Skipped: true, ExitCode: -1}
					mu.Unlock()
					return
				}

				res := r.execStep(ctx, step)
				mu.Lock()
				done[step.ID] = res
				mu.Unlock()
			}(st)
		}
		wg.Wait()
	}

	rep := &Report{
		Name:       wf.Name,
		Total:      len(wf.Steps),
		DurationMS: time.Since(start).Milliseconds(),
		Results:    done,
	}
	for _, sr := range done {
		switch {
		case sr.Skipped:
			rep.Skipped++
		case sr.Error == "" && sr.ExitCode == 0:
			rep.Succeeded++
		default:
			rep.Failed++
		}
	}
	return rep, nil
}

func (r *Runner) execStep(ctx context.Context, st Step) StepResult {
	stepStart := time.Now()
	var timeout time.Duration
	if st.TimeoutSec > 0 {
		timeout = time.Duration(st.TimeoutSec * float64(time.Second))
	}

	if st.Language != "" && st.Code != "" && r.interp != nil {
		res, err := r.interp.Run(ctx, interpreter.CodeRequest{
			Language: st.Language,
			Code:     st.Code,
			Timeout:  timeout,
		})
		if err != nil {
			return StepResult{ID: st.ID, ExitCode: -1, Error: err.Error(), DurationMS: time.Since(stepStart).Milliseconds()}
		}
		return StepResult{
			ID:         st.ID,
			SandboxID:  res.SandboxID,
			ExitCode:   res.ExitCode,
			Stdout:     res.Stdout,
			Stderr:     res.Stderr,
			DurationMS: time.Since(stepStart).Milliseconds(),
		}
	}

	sb, err := r.mgr.Create(ctx, sandbox.SandboxConfig{Spec: st.Spec})
	if err != nil {
		return StepResult{ID: st.ID, ExitCode: -1, Error: err.Error(), DurationMS: time.Since(stepStart).Milliseconds()}
	}
	defer func() { _ = r.mgr.Destroy(context.Background(), sb.ID) }()

	ex, err := r.mgr.Exec(ctx, sb.ID, sandbox.ExecRequest{Shell: st.Shell, Timeout: timeout})
	if err != nil {
		return StepResult{ID: st.ID, SandboxID: sb.ID, ExitCode: -1, Error: err.Error(), DurationMS: time.Since(stepStart).Milliseconds()}
	}
	return StepResult{
		ID:         st.ID,
		SandboxID:  sb.ID,
		ExitCode:   ex.ExitCode,
		Stdout:     ex.Stdout,
		Stderr:     ex.Stderr,
		DurationMS: time.Since(stepStart).Milliseconds(),
	}
}
