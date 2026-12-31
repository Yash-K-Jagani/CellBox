package workflow

import (
	"context"
	"strings"
	"testing"

	"cellbox/internal/driver/local"
	"cellbox/internal/interpreter"
	"cellbox/internal/sandbox"
)

func TestWorkflowDAGExecution(t *testing.T) {
	mgr := sandbox.NewManager(local.NewDriver())
	interp := interpreter.NewRunner(mgr, nil)
	runner := NewRunner(mgr, interp)

	rep, err := runner.Run(context.Background(), Workflow{
		Name: "parallel-dag",
		Steps: []Step{
			{ID: "a", Language: "math", Code: "2 + 2"},
			{ID: "b", Language: "base64", Code: "cellbox"},
			{ID: "c", DependsOn: []string{"a", "b"}, Shell: "echo done"},
		},
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if rep.Succeeded != 3 || rep.Failed != 0 || rep.Skipped != 0 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if strings.TrimSpace(rep.Results["a"].Stdout) != "4" {
		t.Fatalf("unexpected step a stdout: %q", rep.Results["a"].Stdout)
	}
}
