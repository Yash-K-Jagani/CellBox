package cluster

import (
	"testing"
	"time"
)

func TestClusterRegistry(t *testing.T) {
	reg := NewRegistry()
	reg.Register(WorkerNode{ID: "w1", Addr: "http://10.0.0.2:8080", Driver: "docker", MaxSandboxes: 16, ActiveCount: 8})
	reg.Register(WorkerNode{ID: "w2", Addr: "http://10.0.0.3:8080", Driver: "docker", LastHeartbeat: time.Now().Add(-5 * time.Minute)})

	live := reg.List(1 * time.Minute)
	if len(live) != 1 || live[0].ID != "w1" {
		t.Fatalf("expected only w1 live, got %+v", live)
	}

	reg.Register(WorkerNode{ID: "w3", Addr: "http://10.0.0.4:8080", MaxSandboxes: 10, ActiveCount: 2})
	reg.Register(WorkerNode{ID: "w4", Addr: "http://10.0.0.5:8080", MaxSandboxes: 10, ActiveCount: 0})
	best, ok := reg.LeastLoaded(1 * time.Minute)
	if !ok || best.ID != "w4" {
		t.Fatalf("expected w4 as least loaded, got %+v ok=%v", best, ok)
	}

	rt := NewRouter()
	rt.Bind("cb-1", best.Addr)
	if addr, ok := rt.Lookup("cb-1"); !ok || addr != best.Addr {
		t.Fatalf("expected route to %s, got %s", best.Addr, addr)
	}
	rt.Unbind("cb-1")
	if _, ok := rt.Lookup("cb-1"); ok {
		t.Fatalf("expected route to be unbound")
	}

	// Region + tag matching & optimistic AdjustActive
	reg.Register(WorkerNode{ID: "eu-gpu", Addr: "http://10.0.0.6:8080", Region: "eu-west", Tags: []string{"gpu", "docker"}, MaxSandboxes: 4})
	reg.AdjustActive("eu-gpu", 1)
	if m, ok := reg.LeastLoadedMatching(1*time.Minute, "eu-west", []string{"gpu"}); !ok || m.ID != "eu-gpu" || m.ActiveCount != 1 {
		t.Fatalf("expected eu-gpu with ActiveCount=1, got %+v ok=%v", m, ok)
	}
	sum := reg.Summary(1 * time.Minute)
	if sum.Workers < 4 || sum.TotalCapacity <= 0 {
		t.Fatalf("unexpected cluster summary: %+v", sum)
	}

	if hb, ok := reg.Heartbeat("w1", 3); !ok || hb.ActiveCount != 3 {
		t.Fatalf("expected w1 heartbeat ActiveCount=3, got %+v ok=%v", hb, ok)
	}
	reg.Register(WorkerNode{ID: "stale-node", Addr: "http://10.0.0.99:8080", LastHeartbeat: time.Now().Add(-10 * time.Minute)})
	evicted := reg.EvictStale(1 * time.Minute)
	if len(evicted) != 1 || evicted[0] != "stale-node" {
		t.Fatalf("expected stale-node evicted, got %v", evicted)
	}

	dec := reg.EvaluateScale(1*time.Minute, 0.8, 0.2)
	if dec.Action == "" {
		t.Fatalf("expected non-empty scale decision")
	}

	reg.Register(WorkerNode{ID: "us-fast", Addr: "http://10.0.1.1:8080", Region: "us-east", MaxSandboxes: 10, ActiveCount: 1})
	reg.Register(WorkerNode{ID: "us-slow", Addr: "http://10.0.1.2:8080", Region: "us-east", MaxSandboxes: 10, ActiveCount: 1})
	reg.RecordLatency("us-fast", 5.0)
	reg.RecordLatency("us-slow", 120.0)
	if pick, ok := reg.BestLatencyAware(1*time.Minute, "us-east", nil); !ok || pick.ID != "us-fast" {
		t.Fatalf("expected us-fast, got %+v ok=%v", pick, ok)
	}
}
