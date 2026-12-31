package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"
)

func signTestJWT(t *testing.T, secret string, claims map[string]any) string {
	t.Helper()
	h := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	pBytes, _ := json.Marshal(claims)
	p := base64.RawURLEncoding.EncodeToString(pBytes)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(h + "." + p))
	s := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return h + "." + p + "." + s
}

func TestKeyStoreHS256JWT(t *testing.T) {
	ks := NewKeyStore()
	ks.SetJWTSecret("super-secret")

	tok := signTestJWT(t, "super-secret", map[string]any{
		"tenant_id": "acme-sso",
		"role":      RoleAdmin,
		"exp":       time.Now().Add(time.Minute).Unix(),
	})
	sk, err := ks.Authenticate("Bearer " + tok)
	if err != nil || sk.TenantID != "acme-sso" || sk.Role != RoleAdmin {
		t.Fatalf("JWT Authenticate failed: %+v err=%v", sk, err)
	}

	expired := signTestJWT(t, "super-secret", map[string]any{
		"tenant_id": "acme-sso",
		"exp":       time.Now().Add(-time.Minute).Unix(),
	})
	if _, err := ks.Authenticate("Bearer " + expired); err == nil {
		t.Fatalf("expected expired JWT to fail")
	}
}
