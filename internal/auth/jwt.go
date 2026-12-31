package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// VerifyHS256JWT verifies a standard HS256 JWT token and maps its claims into a ScopedKey.
func VerifyHS256JWT(token, secret string) (ScopedKey, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ScopedKey{}, errors.New("malformed jwt")
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return ScopedKey{}, err
	}
	var hdr struct {
		Alg string `json:"alg"`
	}
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil || hdr.Alg != "HS256" {
		return ScopedKey{}, errors.New("unsupported jwt alg")
	}

	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(parts[0] + "." + parts[1]))
	expectedSig := mac.Sum(nil)
	gotSig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(expectedSig, gotSig) {
		return ScopedKey{}, ErrUnauthorized
	}

	payBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ScopedKey{}, err
	}
	var claims struct {
		Sub          string `json:"sub"`
		TenantID     string `json:"tenant_id"`
		Role         string `json:"role"`
		MaxSandboxes int    `json:"max_sandboxes"`
		Exp          int64  `json:"exp"`
	}
	if err := json.Unmarshal(payBytes, &claims); err != nil {
		return ScopedKey{}, err
	}
	if claims.Exp > 0 && time.Now().Unix() > claims.Exp {
		return ScopedKey{}, ErrUnauthorized
	}
	tenant := claims.TenantID
	if tenant == "" {
		tenant = claims.Sub
	}
	if tenant == "" {
		tenant = "default"
	}
	role := claims.Role
	if role == "" {
		role = RoleOperator
	}
	return ScopedKey{
		ID:           "jwt-" + tenant,
		TenantID:     tenant,
		Role:         role,
		MaxSandboxes: claims.MaxSandboxes,
	}, nil
}
