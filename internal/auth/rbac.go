package auth

import (
	"fmt"
	"strings"
)

// Scope represents a hierarchical org -> project -> tenant RBAC scope.
type Scope struct {
	OrgID     string `json:"org_id"`
	ProjectID string `json:"project_id,omitempty"`
	TenantID  string `json:"tenant_id,omitempty"`
}

// String returns the canonical slash-delimited scope path.
func (s Scope) String() string {
	parts := []string{s.OrgID}
	if s.ProjectID != "" {
		parts = append(parts, s.ProjectID)
	}
	if s.TenantID != "" {
		parts = append(parts, s.TenantID)
	}
	return strings.Join(parts, "/")
}

// Covers returns true if s is equal to or an ancestor of target.
func (s Scope) Covers(target Scope) bool {
	if s.OrgID == "" || s.OrgID != target.OrgID {
		return false
	}
	if s.ProjectID != "" && s.ProjectID != target.ProjectID {
		return false
	}
	if s.TenantID != "" && s.TenantID != target.TenantID {
		return false
	}
	return true
}

// ParseScope parses "org[/project[/tenant]]" into a Scope.
func ParseScope(raw string) (Scope, error) {
	parts := strings.Split(strings.Trim(strings.TrimSpace(raw), "/"), "/")
	if len(parts) == 0 || parts[0] == "" || len(parts) > 3 {
		return Scope{}, fmt.Errorf("invalid scope %q", raw)
	}
	sc := Scope{OrgID: parts[0]}
	if len(parts) >= 2 {
		sc.ProjectID = parts[1]
	}
	if len(parts) == 3 {
		sc.TenantID = parts[2]
	}
	return sc, nil
}
