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
	Region        string    `json:"region,omitempty"`
	Tags          []string  `json:"tags,omitempty"`
	MemoryMB      int64     `json:"memory_mb,omitempty"`
	CPUs          float64   `json:"cpus,omitempty"`
	MaxSandboxes  int       `json:"max_sandboxes"`
	ActiveCount   int       `json:"active_count"`
	LatencyMS     float64   `json:"latency_ms,omitempty"`
	LastHeartbeat time.Time `json:"last_heartbeat"`
}

// Summary aggregates cluster-wide capacity and utilization.
type Summary struct {
	Workers         int `json:"workers"`
	TotalCapacity   int `json:"total_capacity"`
	ActiveSandboxes int `json:"active_sandboxes"`
}

// ScaleDecision recommends scaling worker nodes based on cluster utilization.
type ScaleDecision struct {
	Action           string  `json:"action"` // scale_up, scale_down, hold
	Utilization      float64 `json:"utilization"`
	RecommendedDelta int     `json:"recommended_delta"`
	Reason           string  `json:"reason"`
}

// EvaluateScale recommends whether to add or remove worker nodes.
func (r *Registry) EvaluateScale(maxAge time.Duration, highWatermark, lowWatermark float64) ScaleDecision {
	if highWatermark <= 0 {
		highWatermark = 0.80
	}
	if lowWatermark <= 0 {
		lowWatermark = 0.25
	}
	sum := r.Summary(maxAge)
	if sum.Workers == 0 || sum.TotalCapacity <= 0 {
		return ScaleDecision{Action: "scale_up", Utilization: 1.0, RecommendedDelta: 1, Reason: "no active worker capacity"}
	}
	util := float64(sum.ActiveSandboxes) / float64(sum.TotalCapacity)
	if util >= highWatermark {
		return ScaleDecision{Action: "scale_up", Utilization: util, RecommendedDelta: 1, Reason: "utilization above high watermark"}
	}
	if sum.Workers > 1 && util <= lowWatermark {
		return ScaleDecision{Action: "scale_down", Utilization: util, RecommendedDelta: -1, Reason: "utilization below low watermark"}
	}
	return ScaleDecision{Action: "hold", Utilization: util, RecommendedDelta: 0, Reason: "utilization within target band"}
}

// RecordLatency updates the measured round-trip latency (ms) for a worker node.
func (r *Registry) RecordLatency(workerID string, rttMS float64) {
	r.mu.Lock()
	if w, ok := r.workers[workerID]; ok {
		w.LatencyMS = rttMS
		r.workers[workerID] = w
	}
	r.mu.Unlock()
}

// BestLatencyAware picks the best matching worker balancing utilization and network RTT.
func (r *Registry) BestLatencyAware(maxAge time.Duration, region string, requiredTags []string) (WorkerNode, bool) {
	candidates := r.List(maxAge)
	var best WorkerNode
	bestScore := 1e18
	found := false
	for _, w := range candidates {
		if region != "" && w.Region != region {
			continue
		}
		if w.MaxSandboxes > 0 && w.ActiveCount >= w.MaxSandboxes {
			continue
		}
		util := float64(w.ActiveCount) / float64(max(1, w.MaxSandboxes))
		score := util*100.0 + w.LatencyMS
		if !found || score < bestScore {
			best = w
			bestScore = score
			found = true
		}
	}
	return best, found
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

// Heartbeat updates a registered worker's timestamp and active sandbox count.
func (r *Registry) Heartbeat(workerID string, activeCount int) (WorkerNode, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	w, ok := r.workers[workerID]
	if !ok {
		return WorkerNode{}, false
	}
	w.LastHeartbeat = time.Now()
	if activeCount >= 0 {
		w.ActiveCount = activeCount
	}
	r.workers[workerID] = w
	return w, true
}

// EvictStale removes all workers whose heartbeat is older than maxAge and returns their IDs.
func (r *Registry) EvictStale(maxAge time.Duration) []string {
	if maxAge <= 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	var evicted []string
	for id, w := range r.workers {
		if now.Sub(w.LastHeartbeat) > maxAge {
			delete(r.workers, id)
			evicted = append(evicted, id)
		}
	}
	return evicted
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
	return r.LeastLoadedMatching(maxAge, "", nil)
}

// LeastLoadedMatching selects the least-loaded live worker matching optional region and required tags.
func (r *Registry) LeastLoadedMatching(maxAge time.Duration, region string, requiredTags []string) (WorkerNode, bool) {
	live := r.List(maxAge)
	var candidates []WorkerNode
	for _, w := range live {
		if w.MaxSandboxes > 0 && w.ActiveCount >= w.MaxSandboxes {
			continue
		}
		if region != "" && w.Region != region {
			continue
		}
		if !hasAllTags(w.Tags, requiredTags) {
			continue
		}
		candidates = append(candidates, w)
	}
	if len(candidates) == 0 {
		return WorkerNode{}, false
	}
	best := candidates[0]
	bestScore := utilization(best)
	for _, w := range candidates[1:] {
		if sc := utilization(w); sc < bestScore {
			best = w
			bestScore = sc
		}
	}
	return best, true
}

// AdjustActive updates a worker's active sandbox count optimistically between heartbeats.
func (r *Registry) AdjustActive(workerID string, delta int) {
	r.mu.Lock()
	if w, ok := r.workers[workerID]; ok {
		w.ActiveCount += delta
		if w.ActiveCount < 0 {
			w.ActiveCount = 0
		}
		r.workers[workerID] = w
	}
	r.mu.Unlock()
}

// Summary returns cluster-wide worker count, capacity, and active sandboxes.
func (r *Registry) Summary(maxAge time.Duration) Summary {
	live := r.List(maxAge)
	s := Summary{Workers: len(live)}
	for _, w := range live {
		s.TotalCapacity += w.MaxSandboxes
		s.ActiveSandboxes += w.ActiveCount
	}
	return s
}

func hasAllTags(have, need []string) bool {
	if len(need) == 0 {
		return true
	}
	set := make(map[string]struct{}, len(have))
	for _, t := range have {
		set[t] = struct{}{}
	}
	for _, req := range need {
		if _, ok := set[req]; !ok {
			return false
		}
	}
	return true
}

func utilization(w WorkerNode) float64 {
	if w.MaxSandboxes <= 0 {
		return float64(w.ActiveCount)
	}
	return float64(w.ActiveCount) / float64(w.MaxSandboxes)
}
