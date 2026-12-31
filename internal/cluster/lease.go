package cluster

import (
	"sync"
	"time"
)

// LeaderLease provides TTL-based leader election for HA control-plane replicas.
type LeaderLease struct {
	mu        sync.Mutex
	holder    string
	expiresAt time.Time
	ttl       time.Duration
}

// NewLeaderLease creates a LeaderLease with the given lease duration.
func NewLeaderLease(ttl time.Duration) *LeaderLease {
	if ttl <= 0 {
		ttl = 15 * time.Second
	}
	return &LeaderLease{ttl: ttl}
}

// TryAcquire attempts to acquire or renew leadership for nodeID.
func (l *LeaderLease) TryAcquire(nodeID string, now time.Time) bool {
	if nodeID == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holder == "" || l.holder == nodeID || !now.Before(l.expiresAt) {
		l.holder = nodeID
		l.expiresAt = now.Add(l.ttl)
		return true
	}
	return false
}

// Holder returns the current leader node ID if the lease has not expired.
func (l *LeaderLease) Holder(now time.Time) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holder != "" && now.Before(l.expiresAt) {
		return l.holder
	}
	return ""
}
