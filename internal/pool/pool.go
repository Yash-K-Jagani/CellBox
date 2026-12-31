package pool

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"cellbox/internal/sandbox"
)

// Config configures a warm container pool for a set of profiles.
type Config struct {
	// SizePerProfile is the target number of pre-warmed sandboxes per profile.
	SizePerProfile int
	// Profiles lists which profiles to pre-warm (defaults to ["coding"]).
	Profiles []string
	// BaseConfig provides defaults for pooled sandboxes.
	BaseConfig sandbox.SandboxConfig
}

// Stats reports warm pool hit/miss metrics.
type Stats struct {
	WarmHits   int64          `json:"warm_hits"`
	ColdStarts int64          `json:"cold_starts"`
	Idle       map[string]int `json:"idle"`
}

// Pool maintains pre-warmed ephemeral sandboxes for low-latency acquisition.
type Pool struct {
	mgr        *sandbox.Manager
	cfg        Config
	mu         sync.Mutex
	idle       map[string][]*sandbox.Sandbox
	closed     bool
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	warmHits   atomic.Int64
	coldStarts atomic.Int64
}

// New creates a new Pool backed by the given Manager.
func New(mgr *sandbox.Manager, cfg Config) *Pool {
	if cfg.SizePerProfile <= 0 {
		cfg.SizePerProfile = 2
	}
	if len(cfg.Profiles) == 0 {
		cfg.Profiles = []string{sandbox.ProfileCoding}
	}
	return &Pool{
		mgr:  mgr,
		cfg:  cfg,
		idle: make(map[string][]*sandbox.Sandbox),
	}
}

// Start pre-warms sandboxes in the background.
func (p *Pool) Start(ctx context.Context) {
	poolCtx, cancel := context.WithCancel(ctx)
	p.mu.Lock()
	p.cancel = cancel
	p.mu.Unlock()

	for _, prof := range p.cfg.Profiles {
		for i := 0; i < p.cfg.SizePerProfile; i++ {
			p.replenishAsync(poolCtx, prof)
		}
	}
}

// Acquire returns a pre-warmed sandbox if eligible, or creates one on demand.
func (p *Pool) Acquire(ctx context.Context, cfg sandbox.SandboxConfig) (*sandbox.Sandbox, error) {
	prof := cfg.Profile
	if prof == "" {
		prof = sandbox.ProfileCoding
	}

	if canUseWarm(cfg) {
		for {
			p.mu.Lock()
			list := p.idle[prof]
			if len(list) == 0 {
				p.mu.Unlock()
				break
			}
			sb := list[len(list)-1]
			p.idle[prof] = list[:len(list)-1]
			closed := p.closed
			p.mu.Unlock()

			if !closed {
				p.replenishAsync(context.Background(), prof)
			}
			// Discard stale sandboxes that are expired or near expiry (<1m remaining).
			if !sb.ExpiresAt.IsZero() && time.Until(sb.ExpiresAt) < time.Minute {
				_ = p.mgr.Destroy(context.Background(), sb.ID)
				continue
			}
			p.warmHits.Add(1)
			return sb, nil
		}
	}

	p.coldStarts.Add(1)
	return p.mgr.Create(ctx, cfg)
}

// Stats returns a snapshot of pool hit/miss and idle counts.
func (p *Pool) Stats() Stats {
	p.mu.Lock()
	idleCopy := make(map[string]int, len(p.idle))
	for k, v := range p.idle {
		idleCopy[k] = len(v)
	}
	p.mu.Unlock()
	return Stats{
		WarmHits:   p.warmHits.Load(),
		ColdStarts: p.coldStarts.Load(),
		Idle:       idleCopy,
	}
}

// Release destroys a sandbox after use.
func (p *Pool) Release(ctx context.Context, id string) error {
	return p.mgr.Destroy(ctx, id)
}

// IdleCount returns the current number of pre-warmed sandboxes for a profile.
func (p *Pool) IdleCount(profile string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.idle[profile])
}

// Close stops replenishment and destroys all idle pooled sandboxes.
func (p *Pool) Close(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	cancel := p.cancel
	var toDestroy []*sandbox.Sandbox
	for prof, list := range p.idle {
		toDestroy = append(toDestroy, list...)
		delete(p.idle, prof)
	}
	p.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	p.wg.Wait()

	var firstErr error
	for _, sb := range toDestroy {
		if err := p.mgr.Destroy(ctx, sb.ID); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (p *Pool) replenishAsync(ctx context.Context, profile string) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.wg.Add(1)
	p.mu.Unlock()

	go func() {
		defer p.wg.Done()
		cfg := p.cfg.BaseConfig
		cfg.ID = ""
		cfg.Profile = profile
		if cfg.Spec == "" && profile == sandbox.ProfileCoding {
			cfg.Spec = "coding"
		}

		sb, err := p.mgr.Create(ctx, cfg)
		if err != nil {
			return
		}

		p.mu.Lock()
		if p.closed || len(p.idle[profile]) >= p.cfg.SizePerProfile {
			p.mu.Unlock()
			_ = p.mgr.Destroy(context.Background(), sb.ID)
			return
		}
		p.idle[profile] = append(p.idle[profile], sb)
		p.mu.Unlock()
	}()
}

// canUseWarm returns true only when the request has no custom overrides that require fresh container creation.
func canUseWarm(cfg sandbox.SandboxConfig) bool {
	return cfg.ID == "" &&
		(cfg.Spec == "" || cfg.Spec == "coding") &&
		cfg.Image == "" &&
		cfg.WorkspaceHostPath == "" &&
		len(cfg.Env) == 0 &&
		(cfg.NetworkMode == "" || cfg.NetworkMode == sandbox.NetworkNone) &&
		len(cfg.AllowedDomains) == 0 &&
		cfg.ProxyURL == ""
}
