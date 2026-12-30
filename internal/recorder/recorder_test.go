package recorder

import "testing"

func TestRecorderLifecycle(t *testing.T) {
	rec := NewRecorder()
	rec.Record("sb-1", Frame{
		Kind:       "exec",
		Input:      map[string]any{"shell": "echo hi"},
		Output:     map[string]any{"exit_code": 0, "stdout": "hi\n"},
		DurationMS: 12,
	})
	rec.Record("sb-1", Frame{
		Kind:  "file_write",
		Input: map[string]any{"path": "/workspace/a.txt", "content": "hello"},
	})

	frames := rec.Get("sb-1")
	if len(frames) != 2 {
		t.Fatalf("expected 2 frames, got %d", len(frames))
	}
	if frames[0].Seq != 1 || frames[1].Seq != 2 {
		t.Fatalf("unexpected seq numbers: %d, %d", frames[0].Seq, frames[1].Seq)
	}
	if frames[0].Timestamp.IsZero() {
		t.Fatalf("expected non-zero timestamp")
	}

	rec.Clear("sb-1")
	if got := rec.Get("sb-1"); len(got) != 0 {
		t.Fatalf("expected 0 frames after clear, got %d", len(got))
	}
}
