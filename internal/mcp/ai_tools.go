package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"

	"cellbox/internal/sandbox"
)

const (
	defaultMaxOutputBytes = 32 * 1024
	defaultMaxSearchHits  = 50
	maxSearchFileBytes    = 512 * 1024
	maxSearchDepth        = 8
)

const serverInstructions = `CellBox is an AI-first sandbox runtime. Recommended workflow:
1. For one-shot snippets (Python, JS, math, JSON, YAML, base64, etc.), call sandbox_run_code directly.
2. For multi-step work, create a sandbox with sandbox_create using the best spec (coding, python-dev, node-dev, strict-interpreter, gpu-ml, etc.).
3. Prefer sandbox_search and sandbox_edit_file over shell grep or full-file rewrites to save tokens and avoid mistakes.
4. Verify changes with sandbox_test (auto-detects go, pytest, npm, cargo).
5. Checkpoint risky changes with sandbox_snapshot or branch with sandbox_fork; coordinate shared sandboxes with sandbox_lock and sandbox_memory.
6. Clean up with sandbox_destroy or sandbox_batch_destroy when finished. Large exec outputs are automatically head+tail truncated (override with max_output_bytes) and failures include a structured hint.`

// truncateOutput keeps the head (60%) and tail (40%) when s exceeds maxBytes.
func truncateOutput(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		maxBytes = defaultMaxOutputBytes
	}
	if len(s) <= maxBytes {
		return s, false
	}
	head := (maxBytes * 6) / 10
	tail := maxBytes - head
	if tail < 0 {
		tail = 0
	}
	omitted := len(s) - head - tail
	marker := fmt.Sprintf("\n... [truncated %d bytes for context efficiency] ...\n", omitted)
	return s[:head] + marker + s[len(s)-tail:], true
}

// inferErrorHint returns a concise, actionable recovery hint for common execution failures.
func inferErrorHint(exitCode int, stdout, stderr string) string {
	if exitCode == 0 {
		return ""
	}
	combined := strings.ToLower(stdout + "\n" + stderr)
	switch {
	case exitCode == 137 || strings.Contains(combined, "out of memory") || strings.Contains(combined, "oomkilled"):
		return "Process likely ran out of memory; reduce input size or create a sandbox with a higher memory limit."
	case strings.Contains(combined, "modulenotfounderror") || strings.Contains(combined, "no module named"):
		return "A Python module is missing; install it in the sandbox (e.g. pip install <pkg>) or use the python-dev/data-science spec."
	case strings.Contains(combined, "cannot find module"):
		return "A Node.js module is missing; run npm install or verify the import path."
	case strings.Contains(combined, "command not found") || strings.Contains(combined, "is not recognized as an internal or external command"):
		return "Executable not found in PATH; install the tool or choose a sandbox spec that includes it."
	case strings.Contains(combined, "permission denied"):
		return "Permission denied; check file permissions or ensure the path is inside /workspace."
	case strings.Contains(combined, "syntaxerror") || strings.Contains(combined, "unexpected token"):
		return "Syntax error in code; inspect the reported line and fix it with sandbox_edit_file."
	case strings.Contains(combined, "address already in use") || strings.Contains(combined, "eaddrinuse"):
		return "Port is already in use; choose a different port or stop the conflicting process."
	case strings.Contains(combined, "enoent") || strings.Contains(combined, "no such file or directory") || strings.Contains(combined, "cannot find the path specified"):
		return "Target file or directory does not exist; use sandbox_list_dir or sandbox_search to locate the correct path."
	case strings.Contains(combined, "timed out") || strings.Contains(combined, "deadline exceeded"):
		return "Command timed out; optimize the operation or pass a larger timeout_sec."
	default:
		return ""
	}
}

func (s *Server) handleEditFile(ctx context.Context, rawArgs json.RawMessage) (any, bool) {
	var args struct {
		SandboxID  string `json:"sandbox_id"`
		Path       string `json:"path"`
		OldText    string `json:"old_text"`
		NewText    string `json:"new_text"`
		ReplaceAll bool   `json:"replace_all"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	if args.SandboxID == "" || args.Path == "" || args.OldText == "" {
		return map[string]string{"error": "sandbox_id, path, and old_text are required"}, true
	}
	data, err := s.mgr.ReadFile(ctx, args.SandboxID, args.Path)
	if err != nil {
		return map[string]any{
			"error": err.Error(),
			"hint":  inferErrorHint(1, "", err.Error()),
		}, true
	}
	content := string(data)
	count := strings.Count(content, args.OldText)
	if count == 0 {
		return map[string]any{
			"error": "old_text not found in " + args.Path,
			"hint":  "Read the exact lines with sandbox_read_file or locate them with sandbox_search before retrying.",
		}, true
	}
	if count > 1 && !args.ReplaceAll {
		return map[string]any{
			"error": fmt.Sprintf("old_text matched %d times in %s", count, args.Path),
			"hint":  "Provide more surrounding context in old_text to match uniquely, or set replace_all: true.",
		}, true
	}
	var updated string
	replaced := 1
	if args.ReplaceAll {
		updated = strings.ReplaceAll(content, args.OldText, args.NewText)
		replaced = count
	} else {
		updated = strings.Replace(content, args.OldText, args.NewText, 1)
	}
	if err := s.mgr.WriteFile(ctx, args.SandboxID, args.Path, []byte(updated), 0o644); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	return map[string]any{
		"status":       "ok",
		"path":         args.Path,
		"replacements": replaced,
	}, false
}

type searchMatch struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

func shouldSkipSearchDir(name string) bool {
	switch name {
	case ".git", "node_modules", "__pycache__", ".venv", "venv", ".gocache", "dist", "target":
		return true
	default:
		return false
	}
}

func (s *Server) handleSearch(ctx context.Context, rawArgs json.RawMessage) (any, bool) {
	var args struct {
		SandboxID  string `json:"sandbox_id"`
		Pattern    string `json:"pattern"`
		Path       string `json:"path"`
		Regex      bool   `json:"regex"`
		MaxResults int    `json:"max_results"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	if args.SandboxID == "" || args.Pattern == "" {
		return map[string]string{"error": "sandbox_id and pattern are required"}, true
	}
	root := args.Path
	if root == "" {
		root = sandbox.DefaultWorkspaceDir
	}
	maxResults := args.MaxResults
	if maxResults <= 0 {
		maxResults = defaultMaxSearchHits
	}

	var re *regexp.Regexp
	if args.Regex {
		var err error
		re, err = regexp.Compile(args.Pattern)
		if err != nil {
			return map[string]string{"error": "invalid regex: " + err.Error()}, true
		}
	}

	matches := make([]searchMatch, 0, 16)
	truncated := false

	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if truncated || depth > maxSearchDepth {
			return
		}
		entries, err := s.mgr.ListDir(ctx, args.SandboxID, dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if truncated {
				return
			}
			entryPath := e.Path
			if entryPath == "" {
				entryPath = path.Join(dir, e.Name)
			}
			if e.IsDir {
				if !shouldSkipSearchDir(e.Name) {
					walk(entryPath, depth+1)
				}
				continue
			}
			if e.Size > maxSearchFileBytes {
				continue
			}
			data, err := s.mgr.ReadFile(ctx, args.SandboxID, entryPath)
			if err != nil || bytes.IndexByte(data, 0) >= 0 {
				continue
			}
			lines := strings.Split(string(data), "\n")
			for i, line := range lines {
				hit := false
				if re != nil {
					hit = re.MatchString(line)
				} else {
					hit = strings.Contains(line, args.Pattern)
				}
				if !hit {
					continue
				}
				text := strings.TrimRight(line, "\r")
				if len(text) > 240 {
					text = text[:240] + "..."
				}
				matches = append(matches, searchMatch{
					Path: entryPath,
					Line: i + 1,
					Text: text,
				})
				if len(matches) >= maxResults {
					truncated = true
					return
				}
			}
		}
	}
	walk(root, 0)

	return map[string]any{
		"pattern":   args.Pattern,
		"count":     len(matches),
		"truncated": truncated,
		"matches":   matches,
	}, false
}

func (s *Server) handleTest(ctx context.Context, rawArgs json.RawMessage) (any, bool) {
	var args struct {
		SandboxID string `json:"sandbox_id"`
		Framework string `json:"framework"`
		Target    string `json:"target"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	if args.SandboxID == "" {
		return map[string]string{"error": "sandbox_id is required"}, true
	}
	fw := strings.ToLower(strings.TrimSpace(args.Framework))
	if fw == "" || fw == "auto" {
		entries, _ := s.mgr.ListDir(ctx, args.SandboxID, sandbox.DefaultWorkspaceDir)
		for _, e := range entries {
			switch e.Name {
			case "go.mod":
				fw = "go"
			case "package.json":
				fw = "npm"
			case "Cargo.toml":
				fw = "cargo"
			case "pytest.ini", "pyproject.toml":
				fw = "pytest"
			}
		}
	}
	var cmd []string
	switch fw {
	case "go":
		target := args.Target
		if target == "" {
			target = "./..."
		}
		cmd = []string{"go", "test", target}
	case "npm", "node", "jest", "vitest":
		cmd = []string{"npm", "test"}
	case "cargo", "rust":
		cmd = []string{"cargo", "test"}
	default:
		fw = "pytest"
		cmd = []string{"pytest"}
		if args.Target != "" {
			cmd = append(cmd, args.Target)
		}
	}
	res, err := s.mgr.Exec(ctx, args.SandboxID, sandbox.ExecRequest{
		Cmd:     cmd,
		WorkDir: sandbox.DefaultWorkspaceDir,
	})
	if err != nil {
		return map[string]any{
			"framework": fw,
			"passed":    false,
			"error":     err.Error(),
			"hint":      inferErrorHint(1, "", err.Error()),
		}, true
	}
	stdout, stdoutTrunc := truncateOutput(res.Stdout, defaultMaxOutputBytes)
	stderr, stderrTrunc := truncateOutput(res.Stderr, defaultMaxOutputBytes)
	out := map[string]any{
		"framework":   fw,
		"passed":      res.ExitCode == 0 && !res.TimedOut,
		"exit_code":   res.ExitCode,
		"stdout":      stdout,
		"stderr":      stderr,
		"duration_ms": res.Duration.Milliseconds(),
		"timed_out":   res.TimedOut,
	}
	if stdoutTrunc || stderrTrunc {
		out["truncated"] = true
	}
	if hint := inferErrorHint(res.ExitCode, res.Stdout, res.Stderr); hint != "" {
		out["hint"] = hint
	}
	return out, false
}
