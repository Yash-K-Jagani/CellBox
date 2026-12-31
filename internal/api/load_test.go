package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cellbox/internal/driver/local"
	"cellbox/internal/interpreter"
	"cellbox/internal/sandbox"
	"cellbox/internal/snapshot"
)

func TestConcurrentLoadAndZeroLeaks(t *testing.T) {
	mgr := sandbox.NewManager(local.NewDriver())
	mgr.SetMaxSandboxes(128)
	srv := NewServer(mgr, nil, interpreter.NewRunner(mgr, nil), snapshot.NewManager(mgr, t.TempDir()))
	ts := httptest.NewServer(srv)
	defer ts.Close()

	const workers = 50
	var failed atomic.Int64
	latencies := make([]time.Duration, workers)
	var wg sync.WaitGroup
	cli := ts.Client()

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			start := time.Now()
			// Create
			reqBody, _ := json.Marshal(map[string]any{"spec": "coding"})
			resp, err := cli.Post(ts.URL+"/v1/sandboxes", "application/json", bytes.NewReader(reqBody))
			if err != nil || resp.StatusCode != http.StatusCreated {
				failed.Add(1)
				return
			}
			var sb map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&sb)
			_ = resp.Body.Close()
			id, _ := sb["id"].(string)
			if id == "" {
				failed.Add(1)
				return
			}

			// Native code run
			codeBody, _ := json.Marshal(map[string]any{"language": "math", "code": "sqrt(144) + 2**3"})
			cResp, err := cli.Post(ts.URL+"/v1/code/run", "application/json", bytes.NewReader(codeBody))
			if err != nil || cResp.StatusCode != http.StatusOK {
				failed.Add(1)
			}
			if cResp != nil {
				_ = cResp.Body.Close()
			}

			// Destroy
			delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/v1/sandboxes/"+id, nil)
			dResp, err := cli.Do(delReq)
			if err != nil || dResp.StatusCode != http.StatusOK {
				failed.Add(1)
			}
			if dResp != nil {
				_ = dResp.Body.Close()
			}
			latencies[idx] = time.Since(start)
		}(i)
	}
	wg.Wait()

	if failed.Load() != 0 {
		t.Fatalf("expected 0 failed concurrent workers, got %d", failed.Load())
	}
	if rem := len(mgr.List()); rem != 0 {
		t.Fatalf("expected 0 leaked sandboxes, got %d", rem)
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	t.Logf("50 concurrent sandbox lifecycles passed: p50=%v p95=%v max=%v",
		latencies[workers/2], latencies[(workers*95)/100], latencies[workers-1])
}
