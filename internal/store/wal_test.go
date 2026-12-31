package store

import (
	"path/filepath"
	"testing"
)

func TestWALAppendReplayAndCompact(t *testing.T) {
	w := NewWAL(filepath.Join(t.TempDir(), "cellbox.wal"))
	if err := w.Append(WALRecord{Kind: "volume", Key: "v1", Payload: "old"}); err != nil {
		t.Fatalf("Append 1 failed: %v", err)
	}
	if err := w.Append(WALRecord{Kind: "volume", Key: "v1", Payload: "new"}); err != nil {
		t.Fatalf("Append 2 failed: %v", err)
	}
	recs, err := w.Replay()
	if err != nil || len(recs) != 2 {
		t.Fatalf("Replay expected 2 records, got %d err=%v", len(recs), err)
	}
	kept, err := w.Compact()
	if err != nil || kept != 1 {
		t.Fatalf("Compact expected 1 record, got %d err=%v", kept, err)
	}
	after, _ := w.Replay()
	if len(after) != 1 || after[0].Payload != "new" {
		t.Fatalf("unexpected compacted record: %+v", after)
	}
}
