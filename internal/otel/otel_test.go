package otel

import (
	"strings"
	"testing"
	"time"
)

func TestTraceparentAndRecorder(t *testing.T) {
	in := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	tid, pid, sid, tp := ParseOrCreateTraceparent(in)
	if tid != "4bf92f3577b34da6a3ce929d0e0e4736" || pid != "00f067aa0ba902b7" || len(sid) != 16 {
		t.Fatalf("unexpected parse: tid=%s pid=%s sid=%s", tid, pid, sid)
	}
	if !strings.HasPrefix(tp, "00-"+tid+"-"+sid+"-01") {
		t.Fatalf("unexpected traceparent: %s", tp)
	}

	rec := NewRecorder(2)
	rec.Record(Span{TraceID: tid, SpanID: sid, Name: "GET /v1/specs", Status: 200, StartTime: time.Now(), DurationMS: 3})
	got := rec.Recent(10)
	if len(got) != 1 || got[0].Name != "GET /v1/specs" {
		t.Fatalf("unexpected spans: %+v", got)
	}
}
