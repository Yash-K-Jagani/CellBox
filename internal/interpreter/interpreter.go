package interpreter

import (
	"context"
	"fmt"
	"strings"
	"time"

	"cellbox/internal/pool"
	"cellbox/internal/sandbox"
)

// CodeRequest specifies a code snippet to execute in a supported runtime.
type CodeRequest struct {
	Language  string        `json:"language"`
	Code      string        `json:"code"`
	SandboxID string        `json:"sandbox_id,omitempty"`
	Timeout   time.Duration `json:"timeout,omitempty"`
}

// CodeResult contains the execution outcome of a code snippet.
type CodeResult struct {
	SandboxID string        `json:"sandbox_id"`
	Language  string        `json:"language"`
	ExitCode  int           `json:"exit_code"`
	Stdout    string        `json:"stdout"`
	Stderr    string        `json:"stderr"`
	Duration  time.Duration `json:"duration"`
	TimedOut  bool          `json:"timed_out"`
}

type langSpec struct {
	ext       string
	cmd       func(scriptPath string) []string
	inlineCmd func(code string) []string
}

var languages = map[string]langSpec{
	"python": {
		ext:       ".py",
		cmd:       func(p string) []string { return []string{"python3", "-u", p} },
		inlineCmd: func(c string) []string { return []string{"python3", "-u", "-c", c} },
	},
	"py": {
		ext:       ".py",
		cmd:       func(p string) []string { return []string{"python3", "-u", p} },
		inlineCmd: func(c string) []string { return []string{"python3", "-u", "-c", c} },
	},
	"javascript": {
		ext:       ".js",
		cmd:       func(p string) []string { return []string{"node", p} },
		inlineCmd: func(c string) []string { return []string{"node", "-e", c} },
	},
	"js": {
		ext:       ".js",
		cmd:       func(p string) []string { return []string{"node", p} },
		inlineCmd: func(c string) []string { return []string{"node", "-e", c} },
	},
	"node": {
		ext:       ".js",
		cmd:       func(p string) []string { return []string{"node", p} },
		inlineCmd: func(c string) []string { return []string{"node", "-e", c} },
	},
	"bash": {
		ext: ".sh",
		cmd: func(p string) []string { return []string{"bash", p} },
	},
	"sh": {
		ext: ".sh",
		cmd: func(p string) []string { return []string{"/bin/sh", p} },
	},
}

// Runner executes code snippets inside sandboxes (ephemeral or persistent).
type Runner struct {
	mgr  *sandbox.Manager
	pool *pool.Pool
}

// NewRunner creates a code interpreter Runner. pool may be nil.
func NewRunner(mgr *sandbox.Manager, p *pool.Pool) *Runner {
	return &Runner{mgr: mgr, pool: p}
}

// Run executes a code snippet and returns structured output.
func (r *Runner) Run(ctx context.Context, req CodeRequest) (*CodeResult, error) {
	langKey := strings.ToLower(strings.TrimSpace(req.Language))
	spec, ok := languages[langKey]
	if !ok {
		return nil, fmt.Errorf("%w: unsupported language %q (supported: python, javascript, bash, sh)", sandbox.ErrInvalidRequest, req.Language)
	}
	if strings.TrimSpace(req.Code) == "" {
		return nil, fmt.Errorf("%w: code must not be empty", sandbox.ErrInvalidRequest)
	}

	sbID := req.SandboxID
	ephemeral := sbID == ""
	if ephemeral {
		cfg := sandbox.SandboxConfig{Profile: sandbox.ProfileCoding}
		var sb *sandbox.Sandbox
		var err error
		if r.pool != nil {
			sb, err = r.pool.Acquire(ctx, cfg)
		} else {
			sb, err = r.mgr.Create(ctx, cfg)
		}
		if err != nil {
			return nil, err
		}
		sbID = sb.ID
		defer func() {
			go func(id string) {
				if r.pool != nil {
					_ = r.pool.Release(context.Background(), id)
				} else {
					_ = r.mgr.Destroy(context.Background(), id)
				}
			}(sbID)
		}()
	}

	var cmd []string
	if spec.inlineCmd != nil && len(req.Code) <= 4096 && !strings.ContainsRune(req.Code, 0) {
		cmd = spec.inlineCmd(req.Code)
	} else {
		scriptName := fmt.Sprintf(".cellbox_run_%d%s", time.Now().UnixNano(), spec.ext)
		scriptPath := "/workspace/" + scriptName
		if err := r.mgr.WriteFile(ctx, sbID, scriptPath, []byte(req.Code), 0o600); err != nil {
			return nil, fmt.Errorf("write code file: %w", err)
		}
		cmd = spec.cmd(scriptName)
	}

	execRes, err := r.mgr.Exec(ctx, sbID, sandbox.ExecRequest{
		Cmd:     cmd,
		WorkDir: sandbox.DefaultWorkspaceDir,
		Timeout: req.Timeout,
	})
	if err != nil {
		return nil, err
	}

	return &CodeResult{
		SandboxID: sbID,
		Language:  langKey,
		ExitCode:  execRes.ExitCode,
		Stdout:    execRes.Stdout,
		Stderr:    execRes.Stderr,
		Duration:  execRes.Duration,
		TimedOut:  execRes.TimedOut,
	}, nil
}
