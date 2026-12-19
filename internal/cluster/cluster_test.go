package cluster

import (
	"testing"
	"time"
)

func TestClusterRegistry(t *testing.T) {
	reg := NewRegistry()
	reg.Register(WorkerNode{ID: "w1", Addr: "http://10.0.0.2:8080", Driver: "docker", MaxSandboxes: 16})
	reg.Register(WorkerNode{ID: "w2", Addr: "http://10.0.0.3:8080", Driver: "docker", LastHeartbeat: time.Now().Add(-5 * time.Minute)})

	live := reg.List(1 * time.Minute)
	if len(live) != 1 || live[0].ID != "w1" {
		t.Fatalf("expected only w1 live, got %+v", live)
	}
}
