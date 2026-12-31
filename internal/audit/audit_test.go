package audit

import "testing"

func TestAuditHashChainVerification(t *testing.T) {
	l := NewLogger(10)
	l.Record(Event{Action: "sandbox.create", SandboxID: "sb-1", Status: "ok"})
	l.Record(Event{Action: "sandbox.exec", SandboxID: "sb-1", Status: "ok", DurationMS: 12})

	ok, count := l.VerifyChain()
	if !ok || count != 2 {
		t.Fatalf("expected valid chain of 2 events, got ok=%v count=%d", ok, count)
	}

	// Simulate tampering with event 0
	l.mu.Lock()
	l.events[0].Detail = "tampered"
	l.mu.Unlock()

	if ok, _ := l.VerifyChain(); ok {
		t.Fatalf("expected VerifyChain to detect tampering")
	}
	if nd := l.ExportNDJSON(); len(nd) == 0 {
		t.Fatalf("expected non-empty NDJSON export")
	}
}
