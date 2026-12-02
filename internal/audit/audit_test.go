package audit

import "testing"

func TestAuditRingBuffer(t *testing.T) {
	l := NewLogger(3)
	l.Record(Event{Action: "a", Status: "ok"})
	l.Record(Event{Action: "b", Status: "ok"})
	l.Record(Event{Action: "c", Status: "ok"})
	l.Record(Event{Action: "d", Status: "denied"})

	recent := l.Recent(10)
	if len(recent) != 3 {
		t.Fatalf("expected 3 events, got %d", len(recent))
	}
	if recent[0].Action != "d" || recent[2].Action != "b" {
		t.Fatalf("unexpected order: %+v", recent)
	}
}
