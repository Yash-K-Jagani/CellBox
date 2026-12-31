package schedule

import (
	"context"
	"strings"
	"testing"
	"time"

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

	// Verify background Start loop executes due jobs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bgJob, err := sm.Create(Job{Name: "bg-tick", IntervalSec: 1, Language: "math", Code: "3 + 4"})
	if err != nil {
		t.Fatalf("Create bgJob failed: %v", err)
	}
	sm.Start(ctx, 20*time.Millisecond)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		list := sm.List()
		if len(list) == 1 && list[0].RunCount >= 1 && strings.TrimSpace(list[0].LastOutput) == "7" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("background scheduler did not run %s in time", bgJob.ID)
}
