package eval

import (
	"context"
	"sync"
	"time"

	"cellbox/internal/sandbox"
)

// Task defines a single isolated benchmark or verification task.
type Task struct {
	Name       string            `json:"name"`
	Files      map[string]string `json:"files,omitempty"`
	RunCmd     string            `json:"run_cmd,omitempty"`
	CheckCmd   string            `json:"check_cmd"`
	TimeoutSec float64           `json:"timeout_sec,omitempty"`
}

// Suite defines a collection of eval tasks to run in parallel sandboxes.
type Suite struct {
	Name        string `json:"name"`
	Spec        string `json:"spec,omitempty"`
	Concurrency int    `json:"concurrency,omitempty"`
	Tasks       []Task `json:"tasks"`
}

// BuiltinSuite returns a standard multi-task coding verification benchmark suite.
func BuiltinSuite() Suite {
	return Suite{
		Name:        "cellbox-builtin-coding",
		Spec:        "coding",
		Concurrency: 3,
		Tasks: []Task{
			{Name: "shell-echo", CheckCmd: "echo cellbox-eval-ok"},
			{Name: "python-fib", Files: map[string]string{"fib.py": "a,b=0,1\nfor _ in range(10): a,b=b,a+b\nassert a==55\nprint(a)"}, CheckCmd: "python3 fib.py"},
			{Name: "node-json", Files: map[string]string{"test.js": "const d=JSON.parse('{\"ok\":true}'); if(!d.ok) process.exit(1); console.log('ok')"}, CheckCmd: "node test.js"},
		},
	}
}

// TaskResult records the outcome of a single Task.
type TaskResult struct {
	Name       string `json:"name"`
	Passed     bool   `json:"passed"`
	ExitCode   int    `json:"exit_code"`
	Stdout     string `json:"stdout,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMS int64  `json:"duration_ms"`
}

// Report aggregates results for an entire eval Suite.
type Report struct {
	SuiteName  string       `json:"suite_name"`
	Total      int          `json:"total"`
	Passed     int          `json:"passed"`
	Failed     int          `json:"failed"`
	DurationMS int64        `json:"duration_ms"`
	Results    []TaskResult `json:"results"`
}

// Runner executes eval suites in parallel isolated sandboxes.
type Runner struct {
	mgr *sandbox.Manager
}

// NewRunner creates an eval Runner.
func NewRunner(mgr *sandbox.Manager) *Runner {
	return &Runner{mgr: mgr}
}

// Run executes all tasks in the suite with bounded concurrency and returns a Report.
func (r *Runner) Run(ctx context.Context, suite Suite) Report {
	start := time.Now()
	conc := suite.Concurrency
	if conc <= 0 {
		conc = 4
	}
	spec := suite.Spec
	if spec == "" {
		spec = "strict-interpreter"
	}

	results := make([]TaskResult, len(suite.Tasks))
	sem := make(chan struct{}, conc)
	var wg sync.WaitGroup

	for i, task := range suite.Tasks {
		wg.Add(1)
		go func(idx int, t Task) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[idx] = r.runOne(ctx, spec, t)
		}(i, task)
	}
	wg.Wait()

	passed := 0
	for _, res := range results {
		if res.Passed {
			passed++
		}
	}
	return Report{
		SuiteName:  suite.Name,
		Total:      len(results),
		Passed:     passed,
		Failed:     len(results) - passed,
		DurationMS: time.Since(start).Milliseconds(),
		Results:    results,
	}
}

func (r *Runner) runOne(ctx context.Context, spec string, t Task) TaskResult {
	start := time.Now()
	sb, err := r.mgr.Create(ctx, sandbox.SandboxConfig{Spec: spec})
	if err != nil {
		return TaskResult{Name: t.Name, Passed: false, ExitCode: -1, Error: err.Error(), DurationMS: time.Since(start).Milliseconds()}
	}
	defer func() {
		go func(id string) { _ = r.mgr.Destroy(context.Background(), id) }(sb.ID)
	}()

	if len(t.Files) > 0 {
		raw := make(map[string][]byte, len(t.Files))
		for k, v := range t.Files {
			raw[k] = []byte(v)
		}
		if err := r.mgr.WriteFiles(ctx, sb.ID, raw); err != nil {
			return TaskResult{Name: t.Name, Passed: false, ExitCode: -1, Error: err.Error(), DurationMS: time.Since(start).Milliseconds()}
		}
	}

	timeout := sandbox.DefaultExecTimeout
	if t.TimeoutSec > 0 {
		timeout = time.Duration(t.TimeoutSec * float64(time.Second))
	}

	if t.RunCmd != "" {
		res, err := r.mgr.Exec(ctx, sb.ID, sandbox.ExecRequest{Shell: t.RunCmd, Timeout: timeout})
		if err != nil {
			return TaskResult{Name: t.Name, Passed: false, ExitCode: -1, Error: err.Error(), DurationMS: time.Since(start).Milliseconds()}
		}
		if res.ExitCode != 0 {
			return TaskResult{
				Name: t.Name, Passed: false, ExitCode: res.ExitCode,
				Stdout: res.Stdout, Stderr: res.Stderr, DurationMS: time.Since(start).Milliseconds(),
			}
		}
	}

	chk, err := r.mgr.Exec(ctx, sb.ID, sandbox.ExecRequest{Shell: t.CheckCmd, Timeout: timeout})
	if err != nil {
		return TaskResult{Name: t.Name, Passed: false, ExitCode: -1, Error: err.Error(), DurationMS: time.Since(start).Milliseconds()}
	}
	return TaskResult{
		Name:       t.Name,
		Passed:     chk.ExitCode == 0,
		ExitCode:   chk.ExitCode,
		Stdout:     chk.Stdout,
		Stderr:     chk.Stderr,
		DurationMS: time.Since(start).Milliseconds(),
	}
}
