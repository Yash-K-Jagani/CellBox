package auth

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"time"
)

// JWK represents an RSA JSON Web Key (RFC 7517).
type JWK struct {
	Kty string `json:"kty"`
	Kid string `json:"kid,omitempty"`
	Alg string `json:"alg,omitempty"`
	N   string `json:"n"`
	E   string `json:"e"`
}

// ParseRSAPublicKey converts an RSA JWK into a *rsa.PublicKey.
func (j JWK) ParseRSAPublicKey() (*rsa.PublicKey, error) {
	if j.Kty != "RSA" || j.N == "" || j.E == "" {
		return nil, errors.New("invalid RSA JWK")
	}
	nb, err := base64.RawURLEncoding.DecodeString(j.N)
	if err != nil {
		return nil, err
	}
	eb, err := base64.RawURLEncoding.DecodeString(j.E)
	if err != nil {
		return nil, err
	}
	eVal := new(big.Int).SetBytes(eb).Int64()
	if eVal <= 0 {
		return nil, errors.New("invalid RSA exponent")
	}
	return &rsa.PublicKey{
		N: new(big.Int).SetBytes(nb),
		E: int(eVal),
	}, nil
}

// VerifyRS256JWT verifies an asymmetric RS256 OIDC/JWT token against pubKey.
func VerifyRS256JWT(token string, pubKey *rsa.PublicKey, expectedIssuer string) (ScopedKey, error) {
	if pubKey == nil {
		return ScopedKey{}, errors.New("nil RSA public key")
	}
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
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil || hdr.Alg != "RS256" {
		return ScopedKey{}, errors.New("unsupported jwt alg")
	}

	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return ScopedKey{}, err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pubKey, crypto.SHA256, digest[:], sig); err != nil {
		return ScopedKey{}, ErrUnauthorized
	}

	payBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ScopedKey{}, err
	}
	var claims struct {
		Iss          string `json:"iss"`
		Sub          string `json:"sub"`
		TenantID     string `json:"tenant_id"`
		Role         string `json:"role"`
		MaxSandboxes int    `json:"max_sandboxes"`
		Exp          int64  `json:"exp"`
	}
	if err := json.Unmarshal(payBytes, &claims); err != nil {
		return ScopedKey{}, err
	}
	if expectedIssuer != "" && claims.Iss != expectedIssuer {
		return ScopedKey{}, ErrUnauthorized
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
		ID:           "oidc-" + tenant,
		TenantID:     tenant,
		Role:         role,
		MaxSandboxes: claims.MaxSandboxes,
	}, nil
}
