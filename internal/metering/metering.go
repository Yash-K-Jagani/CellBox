package metering

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

var ErrBudgetExceeded = errors.New("tenant budget exceeded")

// TenantUsage aggregates compute and API usage metrics for a tenant.
type TenantUsage struct {
	TenantID         string  `json:"tenant_id"`
	SandboxesCreated int64   `json:"sandboxes_created"`
	ActiveSandboxes  int64   `json:"active_sandboxes"`
	ExecCalls        int64   `json:"exec_calls"`
	CodeRuns         int64   `json:"code_runs"`
	TotalExecMS      int64   `json:"total_exec_ms"`
	SandboxSeconds   int64   `json:"sandbox_seconds"`
	EstimatedCostUSD float64 `json:"estimated_cost_usd"`
}

// Ledger tracks per-tenant usage in a thread-safe in-memory store.
type Ledger struct {
	mu           sync.RWMutex
	tenants      map[string]*TenantUsage
	budgets      map[string]float64
	sandboxStart map[string]time.Time
	sandboxOwner map[string]string
}

// NewLedger creates a new usage metering Ledger.
func NewLedger() *Ledger {
	return &Ledger{
		tenants:      make(map[string]*TenantUsage),
		budgets:      make(map[string]float64),
		sandboxStart: make(map[string]time.Time),
		sandboxOwner: make(map[string]string),
	}
}

func (l *Ledger) getOrCreate(tenantID string) *TenantUsage {
	if tenantID == "" {
		tenantID = "default"
	}
	u, ok := l.tenants[tenantID]
	if !ok {
		u = &TenantUsage{TenantID: tenantID}
		l.tenants[tenantID] = u
	}
	return u
}

// RecordSandboxCreated records a new sandbox provisioned for tenantID.
func (l *Ledger) RecordSandboxCreated(tenantID, sandboxID string) {
	if tenantID == "" {
		tenantID = "default"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	u := l.getOrCreate(tenantID)
	u.SandboxesCreated++
	u.ActiveSandboxes++
	if sandboxID != "" {
		l.sandboxStart[sandboxID] = time.Now()
		l.sandboxOwner[sandboxID] = tenantID
	}
}

// RecordSandboxDestroyed records sandbox termination and accrues SandboxSeconds.
func (l *Ledger) RecordSandboxDestroyed(sandboxID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	owner, ok := l.sandboxOwner[sandboxID]
	if !ok {
		return
	}
	u := l.getOrCreate(owner)
	if u.ActiveSandboxes > 0 {
		u.ActiveSandboxes--
	}
	if start, ok := l.sandboxStart[sandboxID]; ok {
		secs := int64(time.Since(start).Seconds())
		if secs < 1 {
			secs = 1
		}
		u.SandboxSeconds += secs
		delete(l.sandboxStart, sandboxID)
	}
	delete(l.sandboxOwner, sandboxID)
}

// RecordExec records a shell or kernel execution duration for a sandbox's tenant.
func (l *Ledger) RecordExec(sandboxID string, durationMS int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	owner := l.sandboxOwner[sandboxID]
	if owner == "" {
		owner = "default"
	}
	u := l.getOrCreate(owner)
	u.ExecCalls++
	if durationMS > 0 {
		u.TotalExecMS += durationMS
	}
}

// RecordCodeRun records a code-interpreter call for tenantID.
func (l *Ledger) RecordCodeRun(tenantID string, durationMS int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	u := l.getOrCreate(tenantID)
	u.CodeRuns++
	if durationMS > 0 {
		u.TotalExecMS += durationMS
	}
}

func withCost(u TenantUsage) TenantUsage {
	u.EstimatedCostUSD = float64(u.SandboxSeconds)*0.00001 + float64(u.ExecCalls+u.CodeRuns)*0.000002
	return u
}

// Get returns a snapshot of usage for a specific tenant.
func (l *Ledger) Get(tenantID string) TenantUsage {
	if tenantID == "" {
		tenantID = "default"
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	if u, ok := l.tenants[tenantID]; ok {
		return withCost(*u)
	}
	return TenantUsage{TenantID: tenantID}
}

// List returns usage snapshots for all tracked tenants.
func (l *Ledger) List() []TenantUsage {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]TenantUsage, 0, len(l.tenants))
	for _, u := range l.tenants {
		out = append(out, withCost(*u))
	}
	return out
}

// ExportCSV formats a tenant's usage summary as a CSV string.
func (l *Ledger) ExportCSV(tenantID string) string {
	u := l.Get(tenantID)
	return fmt.Sprintf("tenant_id,sandboxes_created,active_sandboxes,exec_calls,code_runs,total_exec_ms,sandbox_seconds,estimated_cost_usd\n%s,%d,%d,%d,%d,%d,%d,%.6f\n",
		u.TenantID, u.SandboxesCreated, u.ActiveSandboxes, u.ExecCalls, u.CodeRuns, u.TotalExecMS, u.SandboxSeconds, u.EstimatedCostUSD)
}

// SetBudget sets a maximum estimated USD spend for tenantID (0 = unlimited).
func (l *Ledger) SetBudget(tenantID string, maxCostUSD float64) {
	if tenantID == "" {
		tenantID = "default"
	}
	l.mu.Lock()
	l.budgets[tenantID] = maxCostUSD
	l.mu.Unlock()
}

// CheckBudget returns ErrBudgetExceeded if tenantID has reached its configured budget.
func (l *Ledger) CheckBudget(tenantID string) error {
	if tenantID == "" {
		tenantID = "default"
	}
	l.mu.RLock()
	limit := l.budgets[tenantID]
	var cur TenantUsage
	if u, ok := l.tenants[tenantID]; ok {
		cur = withCost(*u)
	}
	l.mu.RUnlock()
	if limit > 0 && cur.EstimatedCostUSD >= limit {
		return fmt.Errorf("%w: spent $%.6f >= limit $%.6f", ErrBudgetExceeded, cur.EstimatedCostUSD, limit)
	}
	return nil
}
