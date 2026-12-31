package telemetry

import (
	"testing"
	"time"
)

func TestTraceparentAndCollector(t *testing.T) {
	tid := NewID(16)
	sid := NewID(8)
	hdr := FormatTraceparent(tid, sid)

	gotT, gotS, ok := ParseTraceparent(hdr)
	if !ok || gotT != tid || gotS != sid {
		t.Fatalf("ParseTraceparent failed: ok=%v gotT=%s gotS=%s", ok, gotT, gotS)
	}
	if _, _, ok := ParseTraceparent("invalid"); ok {
		t.Fatalf("expected invalid traceparent to fail")
	}

	c := NewCollector(2)
	c.Record(Span{TraceID: tid, Name: "sandbox.create", StartTime: time.Now(), DurationMS: 12})
	c.Record(Span{TraceID: tid, Name: "sandbox.exec", StartTime: time.Now(), DurationMS: 5})
	c.Record(Span{TraceID: tid, Name: "sandbox.destroy", StartTime: time.Now(), DurationMS: 3})

	rec := c.Recent(10)
	if len(rec) != 2 || rec[0].Name != "sandbox.destroy" {
		t.Fatalf("unexpected recent spans: %+v", rec)
	}
}
