package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"cellbox/internal/driver/local"
	"cellbox/internal/interpreter"
	"cellbox/internal/sandbox"
	"cellbox/internal/snapshot"
)

func newTestMCPServer(t *testing.T) *Server {
	t.Helper()
	drv := local.NewDriver()
	mgr := sandbox.NewManager(drv)
	runner := interpreter.NewRunner(mgr, nil)
	snaps := snapshot.NewManager(mgr, t.TempDir())
	return NewServer(mgr, nil, runner, snaps)
}

func TestInitializeIncludesInstructions(t *testing.T) {
	srv := newTestMCPServer(t)
	resp := srv.handleRequest(context.Background(), rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "initialize",
	})
	res, ok := resp.Result.(map[string]any)
	if !ok {
		t.Fatalf("expected map result, got %T", resp.Result)
	}
	instr, _ := res["instructions"].(string)
	if !strings.Contains(instr, "sandbox_edit_file") || !strings.Contains(instr, "sandbox_test") {
		t.Fatalf("expected AI workflow instructions, got %q", instr)
	}
}

func TestTruncateOutput(t *testing.T) {
	raw := strings.Repeat("A", 600) + "MIDDLE" + strings.Repeat("Z", 600)
	got, trunc := truncateOutput(raw, 200)
	if !trunc {
		t.Fatal("expected truncation")
	}
	if !strings.HasPrefix(got, "AAA") || !strings.HasSuffix(got, "ZZZ") {
		t.Fatalf("expected head and tail preserved, got %q", got)
	}
	if !strings.Contains(got, "[truncated ") {
		t.Fatalf("expected truncation marker, got %q", got)
	}
	same, trunc2 := truncateOutput("short", 200)
	if trunc2 || same != "short" {
		t.Fatalf("expected no truncation for short string, got (%q, %v)", same, trunc2)
	}
}

func TestInferErrorHint(t *testing.T) {
	cases := []struct {
		exit   int
		stderr string
		want   string
	}{
		{0, "ModuleNotFoundError", ""},
		{1, "ModuleNotFoundError: No module named 'pandas'", "Python module"},
		{1, "Error: Cannot find module 'lodash'", "Node.js module"},
		{127, "bash: foo: command not found", "PATH"},
		{1, "SyntaxError: invalid syntax", "Syntax error"},
		{137, "", "out of memory"},
		{1, "Permission denied", "Permission denied"},
	}
	for _, tc := range cases {
		got := inferErrorHint(tc.exit, "", tc.stderr)
		if tc.want == "" && got != "" {
			t.Errorf("exit=%d expected empty hint, got %q", tc.exit, got)
		}
		if tc.want != "" && !strings.Contains(got, tc.want) {
			t.Errorf("exit=%d stderr=%q expected hint containing %q, got %q", tc.exit, tc.stderr, tc.want, got)
		}
	}
}

func TestEditFileAndSearch(t *testing.T) {
	ctx := context.Background()
	srv := newTestMCPServer(t)

	sb, err := srv.mgr.Create(ctx, sandbox.SandboxConfig{Spec: "coding"})
	if err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	defer func() { _ = srv.mgr.Destroy(ctx, sb.ID) }()

	if err := srv.mgr.WriteFile(ctx, sb.ID, "app.py", []byte("def greet():\n    return 'hi'\n# hi again\n"), 0o644); err != nil {
		t.Fatalf("write app.py: %v", err)
	}
	if err := srv.mgr.WriteFile(ctx, sb.ID, ".git/ignored.txt", []byte("greet"), 0o644); err != nil {
		t.Fatalf("write .git/ignored.txt: %v", err)
	}
	if err := srv.mgr.WriteFile(ctx, sb.ID, "bin.dat", []byte("greet\x00binary"), 0o644); err != nil {
		t.Fatalf("write bin.dat: %v", err)
	}

	// Ambiguous replace fails with hint
	ambArgs, _ := json.Marshal(map[string]any{"sandbox_id": sb.ID, "path": "app.py", "old_text": "hi", "new_text": "hello"})
	res, isErr := srv.callTool(ctx, "sandbox_edit_file", ambArgs)
	if !isErr {
		t.Fatalf("expected ambiguous edit error, got %#v", res)
	}

	// Unique replace succeeds
	okArgs, _ := json.Marshal(map[string]any{"sandbox_id": sb.ID, "path": "app.py", "old_text": "return 'hi'", "new_text": "return 'hello'"})
	res, isErr = srv.callTool(ctx, "sandbox_edit_file", okArgs)
	if isErr {
		t.Fatalf("edit failed: %#v", res)
	}
	data, err := srv.mgr.ReadFile(ctx, sb.ID, "app.py")
	if err != nil || !strings.Contains(string(data), "return 'hello'") {
		t.Fatalf("expected edited content, got %q (err=%v)", string(data), err)
	}

	// Replace all succeeds
	allArgs, _ := json.Marshal(map[string]any{"sandbox_id": sb.ID, "path": "app.py", "old_text": "h", "new_text": "H", "replace_all": true})
	res, isErr = srv.callTool(ctx, "sandbox_edit_file", allArgs)
	if isErr || res.(map[string]any)["replacements"] != 2 {
		t.Fatalf("expected 2 replacements, got %#v (err=%v)", res, isErr)
	}

	// Search skips .git and binary files
	searchArgs, _ := json.Marshal(map[string]any{"sandbox_id": sb.ID, "pattern": "greet"})
	sRes, isErr := srv.callTool(ctx, "sandbox_search", searchArgs)
	if isErr {
		t.Fatalf("search failed: %#v", sRes)
	}
	sMap := sRes.(map[string]any)
	if sMap["count"] != 1 {
		t.Fatalf("expected 1 match (skipping .git & binary), got %#v", sMap)
	}
	matches := sMap["matches"].([]searchMatch)
	if matches[0].Line != 1 || !strings.HasSuffix(matches[0].Path, "app.py") {
		t.Fatalf("unexpected match: %#v", matches[0])
	}
}
