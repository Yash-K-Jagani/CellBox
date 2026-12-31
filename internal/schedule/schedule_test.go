package schedule

import (
	"context"
	"strings"
	"testing"

	"cellbox/internal/driver/local"
	"cellbox/internal/interpreter"
	"cellbox/internal/sandbox"
)

func TestScheduleManagerLifecycle(t *testing.T) {
	mgr := sandbox.NewManager(local.NewDriver())
	interp := interpreter.NewRunner(mgr, nil)
	sm := NewManager(mgr, interp)

	job, err := sm.Create(Job{
		Name:        "nightly-math",
		IntervalSec: 300,
		Language:    "math",
		Code:        "6 * 7",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	ran, err := sm.Trigger(context.Background(), job.ID)
	if err != nil {
		t.Fatalf("Trigger failed: %v", err)
	}
	if ran.RunCount != 1 || strings.TrimSpace(ran.LastOutput) != "42" {
		t.Fatalf("unexpected triggered job: %+v", ran)
	}

	if err := sm.Delete(job.ID); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
}
