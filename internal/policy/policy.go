package policy

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"sync"
)

var ErrPolicyDenied = errors.New("blocked by cellbox policy")

// Policy defines deterministic safety guardrails for sandbox execution and file writes.
type Policy struct {
	DeniedCommandPatterns []string `json:"denied_command_patterns,omitempty"`
	ReadOnlyPaths         []string `json:"read_only_paths,omitempty"`
	MaxExecsPerSandbox    int      `json:"max_execs_per_sandbox,omitempty"`
	MaxOutputBytes        int      `json:"max_output_bytes,omitempty"`
}

// DefaultPolicy returns sensible baseline guardrails against destructive commands.
func DefaultPolicy() Policy {
	return Policy{
		DeniedCommandPatterns: []string{
			`rm\s+(-[rRf]+\s+)*(/|\*)(\s|$)`,
			`:\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;`,
			`mkfs\.`,
			`dd\s+if=.*of=/dev/`,
		},
		MaxOutputBytes: 1024 * 1024, // 1 MiB
	}
}

// Engine evaluates commands, file paths, and exec budgets against a Policy.
type Engine struct {
	mu         sync.RWMutex
	policy     Policy
	compiled   []*regexp.Regexp
	execCounts map[string]int
}

// NewEngine creates a policy Engine from the given Policy.
func NewEngine(p Policy) (*Engine, error) {
	e := &Engine{
		execCounts: make(map[string]int),
	}
	if err := e.SetPolicy(p); err != nil {
		return nil, err
	}
	return e, nil
}

// SetPolicy replaces the active policy and compiles command regexes.
func (e *Engine) SetPolicy(p Policy) error {
	compiled := make([]*regexp.Regexp, 0, len(p.DeniedCommandPatterns))
	for _, pat := range p.DeniedCommandPatterns {
		re, err := regexp.Compile(pat)
		if err != nil {
			return fmt.Errorf("compile policy pattern %q: %w", pat, err)
		}
		compiled = append(compiled, re)
	}
	e.mu.Lock()
	e.policy = p
	e.compiled = compiled
	e.mu.Unlock()
	return nil
}

// Policy returns a copy of the active Policy.
func (e *Engine) Policy() Policy {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.policy
}

// CheckExec validates a command and increments the per-sandbox exec budget.
func (e *Engine) CheckExec(sandboxID, command string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	for _, re := range e.compiled {
		if re.MatchString(command) {
			return fmt.Errorf("%w: command matches denied pattern %q", ErrPolicyDenied, re.String())
		}
	}
	if e.policy.MaxExecsPerSandbox > 0 {
		if e.execCounts[sandboxID] >= e.policy.MaxExecsPerSandbox {
			return fmt.Errorf("%w: max execs per sandbox (%d) exceeded", ErrPolicyDenied, e.policy.MaxExecsPerSandbox)
		}
		e.execCounts[sandboxID]++
	}
	return nil
}

// CheckWrite validates whether a container path is writable under the policy.
func (e *Engine) CheckWrite(containerPath string) error {
	clean := path.Clean(containerPath)
	e.mu.RLock()
	defer e.mu.RUnlock()

	for _, ro := range e.policy.ReadOnlyPaths {
		roClean := path.Clean(ro)
		if clean == roClean || strings.HasPrefix(clean, roClean+"/") {
			return fmt.Errorf("%w: path %s is read-only", ErrPolicyDenied, clean)
		}
	}
	return nil
}

// TruncateOutput caps output to MaxOutputBytes if configured.
func (e *Engine) TruncateOutput(s string) string {
	e.mu.RLock()
	limit := e.policy.MaxOutputBytes
	e.mu.RUnlock()
	if limit <= 0 || len(s) <= limit {
		return s
	}
	return s[:limit] + "\n... [truncated by cellbox policy]"
}
