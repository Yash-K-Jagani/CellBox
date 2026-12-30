package interpreter

import (
	"context"
	"strings"
	"testing"

	"cellbox/internal/driver/local"
	"cellbox/internal/sandbox"
)

func TestNativeFastEvaluators(t *testing.T) {
	if res, ok := evalNativeFast("math", "sqrt(144) + 2**3"); !ok || strings.TrimSpace(res.Stdout) != "20" {
		t.Fatalf("math failed: ok=%v res=%+v", ok, res)
	}
	if res, ok := evalNativeFast("json", `{"b":2,"a":1}`); !ok || !strings.Contains(res.Stdout, "\n  \"a\": 1") {
		t.Fatalf("json failed: ok=%v res=%+v", ok, res)
	}
	if res, ok := evalNativeFast("csv", "name,score\nalice,95\n"); !ok || !strings.Contains(res.Stdout, `"alice"`) {
		t.Fatalf("csv failed: ok=%v res=%+v", ok, res)
	}
	if res, ok := evalNativeFast("ini", "[db]\nhost=localhost\n"); !ok || !strings.Contains(res.Stdout, `"localhost"`) {
		t.Fatalf("ini failed: ok=%v res=%+v", ok, res)
	}
	if res, ok := evalNativeFast("crypto", "cellbox"); !ok || !strings.Contains(res.Stdout, "sha256:") {
		t.Fatalf("crypto failed: ok=%v res=%+v", ok, res)
	}
}

func BenchmarkRunnerNativeEval(b *testing.B) {
	mgr := sandbox.NewManager(local.NewDriver())
	runner := NewRunner(mgr, nil)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := runner.Run(ctx, CodeRequest{Language: "math", Code: "sqrt(144) + 2**3 * 4"})
		if err != nil || res.ExitCode != 0 {
			b.Fatalf("unexpected error: %v %+v", err, res)
		}
	}
}
