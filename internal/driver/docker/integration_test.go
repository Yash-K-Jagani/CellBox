//go:build integration

package docker

import (
	"context"
	"sync"
	"testing"
	"time"

	"cellbox/internal/sandbox"
)

func TestDockerDriverIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	drv, err := NewDriver(DefaultImage)
	if err != nil {
		t.Fatalf("NewDriver failed: %v", err)
	}
	defer drv.Close()

	if err := drv.Ping(ctx); err != nil {
		t.Skipf("Docker daemon not available: %v", err)
	}

	mgr := sandbox.NewManager(drv)
	sb, err := mgr.Create(ctx, sandbox.SandboxConfig{Spec: "strict-interpreter"})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	defer func() { _ = mgr.Destroy(context.Background(), sb.ID) }()

	if err := mgr.WriteFile(ctx, sb.ID, "/workspace/hello.py", []byte("print(6 * 7)"), 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	res, err := mgr.Exec(ctx, sb.ID, sandbox.ExecRequest{Cmd: []string{"python3", "/workspace/hello.py"}})
	if err != nil || res.ExitCode != 0 || res.Stdout != "42\n" {
		t.Fatalf("Exec unexpected: %+v err=%v", res, err)
	}

	st, err := drv.Stats(ctx, sb)
	if err != nil || st.MemoryBytes == 0 {
		t.Fatalf("Stats unexpected: %+v err=%v", st, err)
	}

	if err := drv.Pause(ctx, sb); err != nil {
		t.Fatalf("Pause failed: %v", err)
	}
	if err := drv.Unpause(ctx, sb); err != nil {
		t.Fatalf("Unpause failed: %v", err)
	}

	// Concurrent create/destroy smoke check
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := mgr.Create(ctx, sandbox.SandboxConfig{Spec: "strict-interpreter"})
			if err != nil {
				t.Errorf("concurrent Create failed: %v", err)
				return
			}
			_ = mgr.Destroy(ctx, s.ID)
		}()
	}
	wg.Wait()
}
