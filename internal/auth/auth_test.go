package auth

import (
	"errors"
	"net/http"
	"testing"
)

func TestKeyStoreRBAC(t *testing.T) {
	ks := NewKeyStore()
	if ks.Enabled() {
		t.Fatalf("expected disabled keystore initially")
	}

	roKey, roTok, err := ks.CreateKey("team-a", RoleReadOnly, 0)
	if err != nil {
		t.Fatalf("CreateKey readonly failed: %v", err)
	}
	_, opTok, err := ks.CreateKey("team-a", RoleOperator, 5)
	if err != nil {
		t.Fatalf("CreateKey operator failed: %v", err)
	}

	if _, err := ks.Authenticate("Bearer wrong"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized, got %v", err)
	}

	skRO, err := ks.Authenticate("Bearer " + roTok)
	if err != nil || skRO.TenantID != "team-a" {
		t.Fatalf("Authenticate readonly failed: %v", err)
	}
	if err := Authorize(skRO, http.MethodPost, "/v1/sandboxes"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for readonly POST, got %v", err)
	}
	if err := Authorize(skRO, http.MethodGet, "/v1/sandboxes"); err != nil {
		t.Fatalf("unexpected error for readonly GET: %v", err)
	}

	skOp, err := ks.Authenticate("Bearer " + opTok)
	if err != nil {
		t.Fatalf("Authenticate operator failed: %v", err)
	}
	if err := Authorize(skOp, http.MethodPost, "/v1/sandboxes"); err != nil {
		t.Fatalf("unexpected error for operator POST /v1/sandboxes: %v", err)
	}
	if err := Authorize(skOp, http.MethodPut, "/v1/policy"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for operator PUT /v1/policy, got %v", err)
	}

	if !ks.RevokeKey(roKey.ID) {
		t.Fatalf("expected RevokeKey to return true")
	}
	if _, err := ks.Authenticate("Bearer " + roTok); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized after revoke, got %v", err)
	}
}
