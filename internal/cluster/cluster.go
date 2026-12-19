package cluster

import (
	"sync"
	"time"
)

// WorkerNode represents a remote CellBox worker node registered with the control plane.
type WorkerNode struct {
	ID            string    `json:"id"`
	Addr          string    `json:"addr"`
	Driver        string    `json:"driver"`
	MaxSandboxes  int       `json:"max_sandboxes"`
	ActiveCount   int       `json:"active_count"`
	LastHeartbeat time.Time `json:"last_heartbeat"`
}

// Registry tracks active remote worker nodes.
type Registry struct {
	mu      sync.RWMutex
	workers map[string]WorkerNode
}

// NewRegistry creates a worker Registry.
func NewRegistry() *Registry {
	return &Registry{
		workers: make(map[string]WorkerNode),
	}
}

// Register upserts a worker node and updates its heartbeat timestamp.
func (r *Registry) Register(w WorkerNode) WorkerNode {
	if w.LastHeartbeat.IsZero() {
		w.LastHeartbeat = time.Now()
	}
	r.mu.Lock()
	r.workers[w.ID] = w
	r.mu.Unlock()
	return w
}

// List returns all registered workers, optionally pruning stale ones older than maxAge.
func (r *Registry) List(maxAge time.Duration) []WorkerNode {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	out := make([]WorkerNode, 0, len(r.workers))
	for id, w := range r.workers {
		if maxAge > 0 && now.Sub(w.LastHeartbeat) > maxAge {
			delete(r.workers, id)
			continue
		}
		out = append(out, w)
	}
	return out
}

// LeastLoaded returns the live worker with the lowest utilization ratio (ActiveCount / MaxSandboxes).
func (r *Registry) LeastLoaded(maxAge time.Duration) (WorkerNode, bool) {
	live := r.List(maxAge)
	if len(live) == 0 {
		return WorkerNode{}, false
	}
	best := live[0]
	bestScore := utilization(best)
	for _, w := range live[1:] {
		if sc := utilization(w); sc < bestScore {
			best = w
			bestScore = sc
		}
	}
	return best, true
}

func utilization(w WorkerNode) float64 {
	if w.MaxSandboxes <= 0 {
		return float64(w.ActiveCount)
	}
	return float64(w.ActiveCount) / float64(w.MaxSandboxes)
}
