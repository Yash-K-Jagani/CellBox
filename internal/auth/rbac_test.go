package auth

import "testing"

func TestHierarchicalRBACScope(t *testing.T) {
	orgAdmin, err := ParseScope("acme")
	if err != nil {
		t.Fatalf("ParseScope failed: %v", err)
	}
	proj, _ := ParseScope("acme/ml")
	tenant, _ := ParseScope("acme/ml/team-a")
	other, _ := ParseScope("beta/ml/team-a")

	if !orgAdmin.Covers(tenant) {
		t.Fatalf("expected org scope to cover nested tenant")
	}
	if !proj.Covers(tenant) {
		t.Fatalf("expected project scope to cover child tenant")
	}
	if tenant.Covers(proj) {
		t.Fatalf("expected tenant scope not to cover parent project")
	}
	if orgAdmin.Covers(other) {
		t.Fatalf("expected org acme not to cover org beta")
	}
}
