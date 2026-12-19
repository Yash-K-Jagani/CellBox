package snapshot

import (
	"context"
	"errors"
	"testing"

	"cellbox/internal/sandbox"
)

func TestTemplateStoreSaveApplyList(t *testing.T) {
	ctx := context.Background()
	drv := &snapFakeDriver{tarData: []byte("tpl-tar")}
	sbMgr := sandbox.NewManager(drv)
	sb1, _ := sbMgr.Create(ctx, sandbox.SandboxConfig{})
	sb2, _ := sbMgr.Create(ctx, sandbox.SandboxConfig{})

	snapMgr := NewManager(sbMgr, "")
	ts := NewTemplateStore(snapMgr)

	tpl, err := ts.Save(ctx, sb1.ID, "python-ml")
	if err != nil || tpl.Name != "python-ml" {
		t.Fatalf("Save template failed: %+v err=%v", tpl, err)
	}
	if len(ts.List()) != 1 {
		t.Fatalf("expected 1 template")
	}

	if err := ts.Apply(ctx, sb2.ID, "python-ml"); err != nil {
		t.Fatalf("Apply template failed: %v", err)
	}
	if err := ts.Apply(ctx, sb2.ID, "missing"); !errors.Is(err, ErrTemplateNotFound) {
		t.Fatalf("expected ErrTemplateNotFound, got %v", err)
	}
}
