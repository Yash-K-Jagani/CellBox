package metering

import (
	"errors"
	"strings"
	"testing"
)

func TestMeteringLedger(t *testing.T) {
	l := NewLedger()
	l.RecordSandboxCreated("acme", "cb-1")
	l.RecordExec("cb-1", 42)
	l.RecordCodeRun("acme", 15)

	u := l.Get("acme")
	if u.SandboxesCreated != 1 || u.ActiveSandboxes != 1 || u.ExecCalls != 1 || u.CodeRuns != 1 || u.TotalExecMS != 57 {
		t.Fatalf("unexpected usage before destroy: %+v", u)
	}

	l.RecordSandboxDestroyed("cb-1")
	u2 := l.Get("acme")
	if u2.ActiveSandboxes != 0 || u2.SandboxSeconds < 1 || u2.EstimatedCostUSD <= 0 {
		t.Fatalf("unexpected usage after destroy: %+v", u2)
	}
	if len(l.List()) != 1 {
		t.Fatalf("expected 1 tenant in list")
	}
	if csvOut := l.ExportCSV("acme"); !strings.Contains(csvOut, "acme,1,0,1,1,57") {
		t.Fatalf("unexpected CSV export: %q", csvOut)
	}

	l.SetBudget("acme", 0.000001)
	if err := l.CheckBudget("acme"); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded, got %v", err)
	}
}
