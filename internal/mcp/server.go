package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"cellbox/internal/browser"
	"cellbox/internal/collab"
	"cellbox/internal/interpreter"
	"cellbox/internal/kernel"
	"cellbox/internal/pool"
	"cellbox/internal/sandbox"
	"cellbox/internal/snapshot"
	"cellbox/internal/workflow"
)

// Server implements a Model Context Protocol (MCP) server over newline-delimited JSON-RPC 2.0 stdio.
type Server struct {
	mgr     *sandbox.Manager
	pool    *pool.Pool
	runner  *interpreter.Runner
	snaps   *snapshot.Manager
	kernel  *kernel.Manager
	browser *browser.Controller
	collab  *collab.Coordinator
}

// NewServer creates an MCP Server backed by CellBox subsystems.
func NewServer(mgr *sandbox.Manager, p *pool.Pool, runner *interpreter.Runner, snaps *snapshot.Manager) *Server {
	return &Server{
		mgr:     mgr,
		pool:    p,
		runner:  runner,
		snaps:   snaps,
		kernel:  kernel.NewManager(mgr),
		browser: browser.NewController(),
		collab:  collab.NewCoordinator(),
	}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type callToolParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// Serve reads JSON-RPC requests from in and writes responses to out until EOF or context cancellation.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	enc := json.NewEncoder(out)

	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			_ = enc.Encode(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
			})
			continue
		}

		// Notifications have no ID and expect no response.
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}

		resp := s.handleRequest(ctx, req)
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// ServeHTTP handles a single JSON-RPC 2.0 MCP request over HTTP POST (/mcp).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req rpcRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
		})
		return
	}
	if len(req.ID) == 0 || string(req.ID) == "null" {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	resp := s.handleRequest(r.Context(), req)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *Server) handleRequest(ctx context.Context, req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "cellbox",
					"version": "0.1.0",
				},
				"instructions": serverInstructions,
			},
		}
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": toolDefinitions()},
		}
	case "tools/call":
		var params callToolParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "invalid params: " + err.Error()},
			}
		}
		result, isErr := s.callTool(ctx, params.Name, params.Arguments)
		textBytes, _ := json.MarshalIndent(result, "", "  ")
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": string(textBytes)},
				},
				"isError": isErr,
			},
		}
	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

func (s *Server) callTool(ctx context.Context, name string, rawArgs json.RawMessage) (any, bool) {
	switch name {
	case "sandbox_create":
		var cfg sandbox.SandboxConfig
		if len(rawArgs) > 0 {
			if err := json.Unmarshal(rawArgs, &cfg); err != nil {
				return map[string]string{"error": err.Error()}, true
			}
		}
		var sb *sandbox.Sandbox
		var err error
		if s.pool != nil {
			sb, err = s.pool.Acquire(ctx, cfg)
		} else {
			sb, err = s.mgr.Create(ctx, cfg)
		}
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return sb, false

	case "sandbox_exec":
		var args struct {
			SandboxID      string  `json:"sandbox_id"`
			Shell          string  `json:"shell"`
			WorkDir        string  `json:"work_dir"`
			TimeoutSec     float64 `json:"timeout_sec"`
			MaxOutputBytes int     `json:"max_output_bytes"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		req := sandbox.ExecRequest{Shell: args.Shell, WorkDir: args.WorkDir}
		if args.TimeoutSec > 0 {
			req.Timeout = time.Duration(args.TimeoutSec * float64(time.Second))
		}
		res, err := s.mgr.Exec(ctx, args.SandboxID, req)
		if err != nil {
			return map[string]any{
				"error": err.Error(),
				"hint":  inferErrorHint(1, "", err.Error()),
			}, true
		}
		stdout, stdoutTrunc := truncateOutput(res.Stdout, args.MaxOutputBytes)
		stderr, stderrTrunc := truncateOutput(res.Stderr, args.MaxOutputBytes)
		out := map[string]any{
			"exit_code":   res.ExitCode,
			"stdout":      stdout,
			"stderr":      stderr,
			"duration":    res.Duration,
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

	case "sandbox_run_code":
		var args struct {
			Language       string  `json:"language"`
			Code           string  `json:"code"`
			SandboxID      string  `json:"sandbox_id"`
			TimeoutSec     float64 `json:"timeout_sec"`
			MaxOutputBytes int     `json:"max_output_bytes"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		req := interpreter.CodeRequest{
			Language:  args.Language,
			Code:      args.Code,
			SandboxID: args.SandboxID,
		}
		if args.TimeoutSec > 0 {
			req.Timeout = time.Duration(args.TimeoutSec * float64(time.Second))
		}
		res, err := s.runner.Run(ctx, req)
		if err != nil {
			return map[string]any{
				"error": err.Error(),
				"hint":  inferErrorHint(1, "", err.Error()),
			}, true
		}
		stdout, stdoutTrunc := truncateOutput(res.Stdout, args.MaxOutputBytes)
		stderr, stderrTrunc := truncateOutput(res.Stderr, args.MaxOutputBytes)
		out := map[string]any{
			"sandbox_id":  res.SandboxID,
			"language":    res.Language,
			"exit_code":   res.ExitCode,
			"stdout":      stdout,
			"stderr":      stderr,
			"duration":    res.Duration,
			"duration_ms": res.DurationMS,
			"timed_out":   res.TimedOut,
		}
		if stdoutTrunc || stderrTrunc {
			out["truncated"] = true
		}
		if hint := inferErrorHint(res.ExitCode, res.Stdout, res.Stderr); hint != "" {
			out["hint"] = hint
		}
		return out, false

	case "sandbox_edit_file":
		return s.handleEditFile(ctx, rawArgs)

	case "sandbox_search":
		return s.handleSearch(ctx, rawArgs)

	case "sandbox_test":
		return s.handleTest(ctx, rawArgs)

	case "sandbox_read_file":
		var args struct {
			SandboxID string `json:"sandbox_id"`
			Path      string `json:"path"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		data, err := s.mgr.ReadFile(ctx, args.SandboxID, args.Path)
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return map[string]string{"path": args.Path, "content": string(data)}, false

	case "sandbox_write_file":
		var args struct {
			SandboxID string `json:"sandbox_id"`
			Path      string `json:"path"`
			Content   string `json:"content"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		if err := s.mgr.WriteFile(ctx, args.SandboxID, args.Path, []byte(args.Content), 0o644); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return map[string]string{"status": "ok", "path": args.Path}, false

	case "sandbox_list_dir":
		var args struct {
			SandboxID string `json:"sandbox_id"`
			Path      string `json:"path"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		entries, err := s.mgr.ListDir(ctx, args.SandboxID, args.Path)
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return map[string]any{"entries": entries}, false

	case "sandbox_snapshot":
		var args struct {
			SandboxID string `json:"sandbox_id"`
			Label     string `json:"label"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		snap, err := s.snaps.Create(ctx, args.SandboxID, args.Label)
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return snap, false

	case "sandbox_restore":
		var args struct {
			SandboxID  string `json:"sandbox_id"`
			SnapshotID string `json:"snapshot_id"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		if err := s.snaps.Restore(ctx, args.SandboxID, args.SnapshotID); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return map[string]string{"status": "restored", "snapshot_id": args.SnapshotID}, false

	case "sandbox_batch_write":
		var args struct {
			SandboxID string            `json:"sandbox_id"`
			Files     map[string]string `json:"files"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		rawFiles := make(map[string][]byte, len(args.Files))
		for k, v := range args.Files {
			rawFiles[k] = []byte(v)
		}
		if err := s.mgr.WriteFiles(ctx, args.SandboxID, rawFiles); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return map[string]any{"status": "ok", "count": len(rawFiles)}, false

	case "sandbox_list_specs":
		return map[string]any{"specs": sandbox.ListSpecs()}, false

	case "sandbox_kernel_exec":
		var args struct {
			SandboxID  string  `json:"sandbox_id"`
			Language   string  `json:"language"`
			Code       string  `json:"code"`
			TimeoutSec float64 `json:"timeout_sec"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		req := kernel.ExecRequest{
			SandboxID: args.SandboxID,
			Language:  args.Language,
			Code:      args.Code,
		}
		if args.TimeoutSec > 0 {
			req.Timeout = time.Duration(args.TimeoutSec * float64(time.Second))
		}
		res, err := s.kernel.Exec(ctx, req)
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return res, false

	case "sandbox_fork":
		var args struct {
			SandboxID string `json:"sandbox_id"`
			Count     int    `json:"count"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		forks, err := s.snaps.Fork(ctx, args.SandboxID, args.Count, sandbox.SandboxConfig{})
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return map[string]any{"forks": forks}, false

	case "sandbox_git_status":
		var args struct {
			SandboxID string `json:"sandbox_id"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		res, err := s.mgr.Exec(ctx, args.SandboxID, sandbox.ExecRequest{Cmd: []string{"git", "status", "--short", "--branch"}})
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return res, false

	case "sandbox_git_diff":
		var args struct {
			SandboxID string `json:"sandbox_id"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		res, err := s.mgr.Exec(ctx, args.SandboxID, sandbox.ExecRequest{Cmd: []string{"git", "diff"}})
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return res, false

	case "sandbox_git_apply":
		var args struct {
			SandboxID string `json:"sandbox_id"`
			Patch     string `json:"patch"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		res, err := s.mgr.Exec(ctx, args.SandboxID, sandbox.ExecRequest{Cmd: []string{"git", "apply", "-"}, Stdin: args.Patch})
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return res, false

	case "sandbox_clone_repo":
		var args struct {
			SandboxID string `json:"sandbox_id"`
			URL       string `json:"url"`
			Branch    string `json:"branch"`
			Dest      string `json:"dest"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		cmd := []string{"git", "clone", "--depth", "1"}
		if args.Branch != "" {
			cmd = append(cmd, "--branch", args.Branch)
		}
		dest := args.Dest
		if dest == "" {
			dest = "."
		}
		cmd = append(cmd, args.URL, dest)
		res, err := s.mgr.Exec(ctx, args.SandboxID, sandbox.ExecRequest{Cmd: cmd, Timeout: 2 * time.Minute})
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return res, false

	case "sandbox_destroy":
		var args struct {
			SandboxID string `json:"sandbox_id"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		if s.kernel != nil {
			s.kernel.StopSandbox(args.SandboxID)
		}
		var err error
		if s.pool != nil {
			err = s.pool.Release(ctx, args.SandboxID)
		} else {
			err = s.mgr.Destroy(ctx, args.SandboxID)
		}
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return map[string]string{"status": "destroyed", "sandbox_id": args.SandboxID}, false

	case "sandbox_list":
		return map[string]any{"sandboxes": s.mgr.List()}, false

	case "sandbox_fleet_summary":
		list := s.mgr.List()
		bySpec := make(map[string]int)
		var totalMem int64
		var totalCPUs float64
		for _, sb := range list {
			key := sb.Config.Spec
			if key == "" {
				key = sb.Profile
			}
			if key != "" {
				bySpec[key]++
			}
			totalMem += sb.Config.Limits.MemoryMB
			totalCPUs += sb.Config.Limits.CPUs
		}
		return map[string]any{
			"driver":          s.mgr.Driver().Name(),
			"total":           len(list),
			"total_memory_mb": totalMem,
			"total_cpus":      totalCPUs,
			"by_spec":         bySpec,
			"sandboxes":       list,
		}, false

	case "sandbox_batch_exec":
		var args struct {
			IDs   []string `json:"ids"`
			All   bool     `json:"all"`
			Shell string   `json:"shell"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		ids := args.IDs
		if args.All && len(ids) == 0 {
			for _, sb := range s.mgr.List() {
				ids = append(ids, sb.ID)
			}
		}
		results := make([]map[string]any, len(ids))
		var wg sync.WaitGroup
		for i, id := range ids {
			wg.Add(1)
			go func(idx int, sbID string) {
				defer wg.Done()
				res, err := s.mgr.Exec(ctx, sbID, sandbox.ExecRequest{Shell: args.Shell})
				if err != nil {
					results[idx] = map[string]any{"id": sbID, "exit_code": -1, "error": err.Error()}
					return
				}
				results[idx] = map[string]any{
					"id":        sbID,
					"exit_code": res.ExitCode,
					"stdout":    res.Stdout,
					"stderr":    res.Stderr,
				}
			}(i, id)
		}
		wg.Wait()
		return map[string]any{"results": results}, false

	case "sandbox_batch_destroy":
		var args struct {
			IDs []string `json:"ids"`
			All bool     `json:"all"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		ids := args.IDs
		if args.All && len(ids) == 0 {
			for _, sb := range s.mgr.List() {
				ids = append(ids, sb.ID)
			}
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		destroyed := 0
		for _, id := range ids {
			wg.Add(1)
			go func(sbID string) {
				defer wg.Done()
				if s.kernel != nil {
					s.kernel.StopSandbox(sbID)
				}
				if err := s.mgr.Destroy(ctx, sbID); err == nil {
					mu.Lock()
					destroyed++
					mu.Unlock()
				}
			}(id)
		}
		wg.Wait()
		return map[string]any{"destroyed": destroyed}, false

	case "sandbox_run_workflow":
		var wf workflow.Workflow
		if err := json.Unmarshal(rawArgs, &wf); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		rep, err := workflow.NewRunner(s.mgr, s.runner).Run(ctx, wf)
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return rep, false

	case "sandbox_browser":
		var args struct {
			SandboxID string `json:"sandbox_id"`
			Action    string `json:"action"`
			URL       string `json:"url"`
			Selector  string `json:"selector"`
			Text      string `json:"text"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		if _, err := s.mgr.Get(args.SandboxID); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		res, err := s.browser.Execute(ctx, args.SandboxID, browser.ActionRequest{
			Action:   args.Action,
			URL:      args.URL,
			Selector: args.Selector,
			Text:     args.Text,
		})
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return res, false

	case "sandbox_lock":
		var args struct {
			SandboxID string `json:"sandbox_id"`
			Action    string `json:"action"` // acquire, release
			Resource  string `json:"resource"`
			Owner     string `json:"owner"`
			TTLSec    int    `json:"ttl_sec"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		if args.Action == "release" {
			return map[string]any{"released": s.collab.ReleaseLock(args.SandboxID, args.Resource, args.Owner)}, false
		}
		lk, err := s.collab.AcquireLock(args.SandboxID, args.Resource, args.Owner, time.Duration(args.TTLSec)*time.Second)
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return lk, false

	case "sandbox_memory":
		var args struct {
			SandboxID string  `json:"sandbox_id"`
			Key       string  `json:"key"`
			Value     *string `json:"value"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		if args.Key != "" {
			if args.Value == nil {
				mem := s.collab.GetMemory(args.SandboxID)
				return map[string]string{"key": args.Key, "value": mem[args.Key]}, false
			}
			if err := s.collab.SetMemory(args.SandboxID, args.Key, *args.Value); err != nil {
				return map[string]string{"error": err.Error()}, true
			}
			return map[string]string{"status": "ok"}, false
		}
		return map[string]any{"memory": s.collab.GetMemory(args.SandboxID)}, false

	case "sandbox_desktop":
		var args struct {
			SandboxID string `json:"sandbox_id"`
			Action    string `json:"action"`
			X         int    `json:"x"`
			Y         int    `json:"y"`
			Button    string `json:"button"`
			Key       string `json:"key"`
			Text      string `json:"text"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		res, err := s.browser.DesktopAction(ctx, args.SandboxID, browser.DesktopRequest{
			Action: args.Action, X: args.X, Y: args.Y, Button: args.Button, Key: args.Key, Text: args.Text,
		})
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return res, false

	default:
		return map[string]string{"error": fmt.Sprintf("unknown tool: %s", name)}, true
	}
}

func toolDefinitions() []toolDef {
	return []toolDef{
		{
			Name:        "sandbox_create",
			Description: "Create an isolated AI agent sandbox container.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"spec":                map[string]any{"type": "string", "description": "Named spec preset: coding, python-dev, node-dev, or strict-interpreter"},
					"profile":             map[string]any{"type": "string", "description": "coding, python, or node"},
					"workspace_host_path": map[string]any{"type": "string", "description": "Optional host directory to mount at /workspace"},
					"network_mode":        map[string]any{"type": "string", "description": "none (default) or bridge"},
				},
			},
		},
		{
			Name:        "sandbox_exec",
			Description: "Execute a shell command inside an existing sandbox.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id", "shell"},
				"properties": map[string]any{
					"sandbox_id":  map[string]any{"type": "string"},
					"shell":       map[string]any{"type": "string"},
					"work_dir":    map[string]any{"type": "string"},
					"timeout_sec": map[string]any{"type": "number"},
				},
			},
		},
		{
			Name:        "sandbox_run_code",
			Description: "Run Python, JavaScript/Node, or Bash code in an ephemeral or existing sandbox.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"language", "code"},
				"properties": map[string]any{
					"language":    map[string]any{"type": "string", "description": "python, javascript, typescript, go, c, cpp, rust, java, ruby, php, perl, powershell, bash, or sh"},
					"code":        map[string]any{"type": "string"},
					"sandbox_id":  map[string]any{"type": "string", "description": "Optional existing sandbox ID"},
					"timeout_sec": map[string]any{"type": "number"},
				},
			},
		},
		{
			Name:        "sandbox_read_file",
			Description: "Read a file from inside a sandbox.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id", "path"},
				"properties": map[string]any{
					"sandbox_id": map[string]any{"type": "string"},
					"path":       map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "sandbox_write_file",
			Description: "Write a file into a sandbox.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id", "path", "content"},
				"properties": map[string]any{
					"sandbox_id": map[string]any{"type": "string"},
					"path":       map[string]any{"type": "string"},
					"content":    map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "sandbox_list_dir",
			Description: "List files and directories inside a sandbox path.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id"},
				"properties": map[string]any{
					"sandbox_id": map[string]any{"type": "string"},
					"path":       map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "sandbox_snapshot",
			Description: "Save a compressed checkpoint of /workspace in a sandbox.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id"},
				"properties": map[string]any{
					"sandbox_id": map[string]any{"type": "string"},
					"label":      map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "sandbox_restore",
			Description: "Restore /workspace in a sandbox from a previously saved snapshot.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id", "snapshot_id"},
				"properties": map[string]any{
					"sandbox_id":  map[string]any{"type": "string"},
					"snapshot_id": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "sandbox_batch_write",
			Description: "Write multiple files into /workspace in a single operation.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id", "files"},
				"properties": map[string]any{
					"sandbox_id": map[string]any{"type": "string"},
					"files":      map[string]any{"type": "object", "description": "Map of workspace-relative path to file content"},
				},
			},
		},
		{
			Name:        "sandbox_list_specs",
			Description: "List built-in CellBox spec presets (resource limits and network profiles).",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "sandbox_kernel_exec",
			Description: "Run Python or JavaScript code in a persistent stateful REPL kernel inside a sandbox (variables and imports persist across calls).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id", "language", "code"},
				"properties": map[string]any{
					"sandbox_id":  map[string]any{"type": "string"},
					"language":    map[string]any{"type": "string", "description": "python or javascript"},
					"code":        map[string]any{"type": "string"},
					"timeout_sec": map[string]any{"type": "number"},
				},
			},
		},
		{
			Name:        "sandbox_fork",
			Description: "Fork a sandbox's /workspace into N parallel sandboxes for concurrent exploration.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id"},
				"properties": map[string]any{
					"sandbox_id": map[string]any{"type": "string"},
					"count":      map[string]any{"type": "integer", "description": "Number of forks (1-16)"},
				},
			},
		},
		{
			Name:        "sandbox_git_status",
			Description: "Run git status --short --branch in /workspace.",
			InputSchema: map[string]any{
				"type":       "object",
				"required":   []string{"sandbox_id"},
				"properties": map[string]any{"sandbox_id": map[string]any{"type": "string"}},
			},
		},
		{
			Name:        "sandbox_git_diff",
			Description: "Run git diff in /workspace.",
			InputSchema: map[string]any{
				"type":       "object",
				"required":   []string{"sandbox_id"},
				"properties": map[string]any{"sandbox_id": map[string]any{"type": "string"}},
			},
		},
		{
			Name:        "sandbox_git_apply",
			Description: "Apply a unified git patch in /workspace.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id", "patch"},
				"properties": map[string]any{
					"sandbox_id": map[string]any{"type": "string"},
					"patch":      map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "sandbox_clone_repo",
			Description: "Shallow-clone a git repository into /workspace.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id", "url"},
				"properties": map[string]any{
					"sandbox_id": map[string]any{"type": "string"},
					"url":        map[string]any{"type": "string"},
					"branch":     map[string]any{"type": "string"},
					"dest":       map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "sandbox_destroy",
			Description: "Destroy a sandbox and free its resources.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id"},
				"properties": map[string]any{
					"sandbox_id": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "sandbox_list",
			Description: "List all active sandboxes with status, spec, profile, and resource limits.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "sandbox_fleet_summary",
			Description: "Get aggregated fleet overview (total sandboxes, memory, CPUs, by_spec, and items).",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "sandbox_batch_exec",
			Description: "Run a shell command in parallel across multiple or all sandboxes.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"shell"},
				"properties": map[string]any{
					"ids":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"all":   map[string]any{"type": "boolean"},
					"shell": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "sandbox_batch_destroy",
			Description: "Destroy multiple or all sandboxes in parallel.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"all": map[string]any{"type": "boolean"},
				},
			},
		},
		{
			Name:        "sandbox_run_workflow",
			Description: "Execute a multi-step DAG workflow across CellBox sandboxes in parallel waves.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"steps"},
				"properties": map[string]any{
					"name":  map[string]any{"type": "string"},
					"steps": map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				},
			},
		},
		{
			Name:        "sandbox_browser",
			Description: "Control a browser session inside a sandbox (navigate, extract_dom, click, type, screenshot).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id", "action"},
				"properties": map[string]any{
					"sandbox_id": map[string]any{"type": "string"},
					"action":     map[string]any{"type": "string"},
					"url":        map[string]any{"type": "string"},
					"selector":   map[string]any{"type": "string"},
					"text":       map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "sandbox_lock",
			Description: "Acquire or release an advisory resource lock in a shared sandbox.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id", "resource", "owner"},
				"properties": map[string]any{
					"sandbox_id": map[string]any{"type": "string"},
					"action":     map[string]any{"type": "string"},
					"resource":   map[string]any{"type": "string"},
					"owner":      map[string]any{"type": "string"},
					"ttl_sec":    map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "sandbox_memory",
			Description: "Read or write shared scratchpad memory for multi-agent coordination in a sandbox.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id"},
				"properties": map[string]any{
					"sandbox_id": map[string]any{"type": "string"},
					"key":        map[string]any{"type": "string"},
					"value":      map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "sandbox_desktop",
			Description: "Perform GUI computer-use mouse/keyboard actions in a sandbox.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id", "action"},
				"properties": map[string]any{
					"sandbox_id": map[string]any{"type": "string"},
					"action":     map[string]any{"type": "string"},
					"x":          map[string]any{"type": "integer"},
					"y":          map[string]any{"type": "integer"},
					"button":     map[string]any{"type": "string"},
					"key":        map[string]any{"type": "string"},
					"text":       map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "sandbox_edit_file",
			Description: "Apply a targeted exact search-and-replace edit to a file inside a sandbox without rewriting the whole file.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id", "path", "old_text", "new_text"},
				"properties": map[string]any{
					"sandbox_id":  map[string]any{"type": "string"},
					"path":        map[string]any{"type": "string"},
					"old_text":    map[string]any{"type": "string"},
					"new_text":    map[string]any{"type": "string"},
					"replace_all": map[string]any{"type": "boolean"},
				},
			},
		},
		{
			Name:        "sandbox_search",
			Description: "Search text or regex recursively inside a sandbox workspace (skips .git, node_modules, binary files).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id", "pattern"},
				"properties": map[string]any{
					"sandbox_id":  map[string]any{"type": "string"},
					"pattern":     map[string]any{"type": "string"},
					"path":        map[string]any{"type": "string"},
					"regex":       map[string]any{"type": "boolean"},
					"max_results": map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "sandbox_test",
			Description: "Run the project's test suite in a sandbox (auto-detects go, pytest, npm, cargo) and return structured results with error hints.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sandbox_id"},
				"properties": map[string]any{
					"sandbox_id": map[string]any{"type": "string"},
					"framework":  map[string]any{"type": "string", "description": "auto, go, pytest, npm, or cargo"},
					"target":     map[string]any{"type": "string"},
				},
			},
		},
	}
}
