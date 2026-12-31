package collab

import (
	"errors"
	"sync"
	"time"
)

var ErrLockHeld = errors.New("lock already held by another agent")

// Lock represents an advisory lease on a sandbox resource (e.g. file path).
type Lock struct {
	Resource  string    `json:"resource"`
	Owner     string    `json:"owner"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Coordinator manages advisory locks and shared scratchpad memory per sandbox.
type Coordinator struct {
	mu     sync.RWMutex
	locks  map[string]map[string]Lock   // sandboxID -> resource -> Lock
	memory map[string]map[string]string // sandboxID -> key -> value
}

// NewCoordinator creates a multi-agent Coordinator.
func NewCoordinator() *Coordinator {
	return &Coordinator{
		locks:  make(map[string]map[string]Lock),
		memory: make(map[string]map[string]string),
	}
}

// AcquireLock acquires or renews an advisory lock for owner with ttl.
func (c *Coordinator) AcquireLock(sandboxID, resource, owner string, ttl time.Duration) (Lock, error) {
	if sandboxID == "" || resource == "" || owner == "" {
		return Lock{}, errors.New("sandbox_id, resource, and owner are required")
	}
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	now := time.Now().UTC()

	c.mu.Lock()
	defer c.mu.Unlock()
	sbLocks, ok := c.locks[sandboxID]
	if !ok {
		sbLocks = make(map[string]Lock)
		c.locks[sandboxID] = sbLocks
	}
	if existing, exists := sbLocks[resource]; exists {
		if now.Before(existing.ExpiresAt) && existing.Owner != owner {
			return existing, ErrLockHeld
		}
	}
	lk := Lock{Resource: resource, Owner: owner, ExpiresAt: now.Add(ttl)}
	sbLocks[resource] = lk
	return lk, nil
}

// ReleaseLock releases an advisory lock held by owner.
func (c *Coordinator) ReleaseLock(sandboxID, resource, owner string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	sbLocks, ok := c.locks[sandboxID]
	if !ok {
		return false
	}
	if existing, exists := sbLocks[resource]; exists && (owner == "" || existing.Owner == owner) {
		delete(sbLocks, resource)
		return true
	}
	return false
}

// SetMemory stores a key-value entry in the sandbox's shared scratchpad.
func (c *Coordinator) SetMemory(sandboxID, key, value string) error {
	if sandboxID == "" || key == "" {
		return errors.New("sandbox_id and key are required")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	mem, ok := c.memory[sandboxID]
	if !ok {
		mem = make(map[string]string)
		c.memory[sandboxID] = mem
	}
	mem[key] = value
	return nil
}

// GetMemory returns a copy of all scratchpad entries for a sandbox.
func (c *Coordinator) GetMemory(sandboxID string) map[string]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	src := c.memory[sandboxID]
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}
