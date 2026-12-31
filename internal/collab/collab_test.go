package collab

import (
	"errors"
	"testing"
	"time"
)

func TestCoordinatorLocksAndMemory(t *testing.T) {
	c := NewCoordinator()

	lk, err := c.AcquireLock("sb-1", "/workspace/main.py", "agent-a", 5*time.Second)
	if err != nil || lk.Owner != "agent-a" {
		t.Fatalf("AcquireLock failed: %v %+v", err, lk)
	}
	if _, err := c.AcquireLock("sb-1", "/workspace/main.py", "agent-b", 5*time.Second); !errors.Is(err, ErrLockHeld) {
		t.Fatalf("expected ErrLockHeld for agent-b, got %v", err)
	}
	if !c.ReleaseLock("sb-1", "/workspace/main.py", "agent-a") {
		t.Fatalf("ReleaseLock failed")
	}
	if _, err := c.AcquireLock("sb-1", "/workspace/main.py", "agent-b", 5*time.Second); err != nil {
		t.Fatalf("expected agent-b to acquire after release, got %v", err)
	}

	if err := c.SetMemory("sb-1", "plan", "step 1 done"); err != nil {
		t.Fatalf("SetMemory failed: %v", err)
	}
	mem := c.GetMemory("sb-1")
	if mem["plan"] != "step 1 done" {
		t.Fatalf("GetMemory mismatch: %+v", mem)
	}
}
