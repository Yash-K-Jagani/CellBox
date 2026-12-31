package wasm

import (
	"context"
	"strings"
	"testing"

	"cellbox/internal/sandbox"
)

func TestWasmDriverWorkspaceAndValidation(t *testing.T) {
	drv := NewDriver()
	if drv.Name() != "wasm" {
		t.Fatalf("expected driver name wasm, got %s", drv.Name())
	}

	ctx := context.Background()
	sb, err := drv.Create(ctx, sandbox.SandboxConfig{
		ID:     "wasm-test-1",
		Limits: sandbox.DefaultLimits(),
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	defer func() { _ = drv.Destroy(ctx, sb) }()

	// Minimal valid WebAssembly module header + Type section + Export section exporting "_start" (func 0)
	validWasm := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x01, 0x00,
		0x07, 0x0a, 0x01, 0x06, '_', 's', 't', 'a', 'r', 't', 0x00, 0x00,
	}
	if err := drv.WriteFile(ctx, sb, "/workspace/hello.wasm", validWasm, 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	res, err := drv.Exec(ctx, sb, sandbox.ExecRequest{
		Cmd: []string{"wasm-validate", "/workspace/hello.wasm"},
	})
	if err != nil {
		t.Fatalf("Exec wasm-validate failed: %v", err)
	}
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "valid wasm binary (version 1") {
		t.Fatalf("unexpected validate result: exit=%d stdout=%q stderr=%q", res.ExitCode, res.Stdout, res.Stderr)
	}

	inspRes, err := drv.Exec(ctx, sb, sandbox.ExecRequest{
		Cmd: []string{"wasm-inspect", "/workspace/hello.wasm"},
	})
	if err != nil || inspRes.ExitCode != 0 || !strings.Contains(inspRes.Stdout, `"type"`) || !strings.Contains(inspRes.Stdout, `"_start"`) {
		t.Fatalf("unexpected wasm-inspect result: err=%v res=%+v", err, inspRes)
	}

	// Verify WASI args construction
	args := drv.buildWasmArgs(sb, "/tmp/mod.wasm", []string{"--flag"}, map[string]string{"A": "1"})
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--dir="+sb.DriverID+"::/workspace") || !strings.Contains(joined, "--env A=1") {
		t.Fatalf("unexpected wasi args: %v", args)
	}
}
