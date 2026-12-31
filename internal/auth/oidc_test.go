package auth

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"testing"
	"time"
)

func TestVerifyRS256JWTAndJWK(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey failed: %v", err)
	}
	jwk := JWK{
		Kty: "RSA",
		Alg: "RS256",
		N:   base64.RawURLEncoding.EncodeToString(priv.PublicKey.N.Bytes()),
		E:   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(priv.PublicKey.E)).Bytes()),
	}
	pub, err := jwk.ParseRSAPublicKey()
	if err != nil {
		t.Fatalf("ParseRSAPublicKey failed: %v", err)
	}

	h := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	pBytes, _ := json.Marshal(map[string]any{
		"iss":       "https://idp.example.com",
		"tenant_id": "enterprise-1",
		"role":      RoleAdmin,
		"exp":       time.Now().Add(time.Minute).Unix(),
	})
	p := base64.RawURLEncoding.EncodeToString(pBytes)
	digest := sha256.Sum256([]byte(h + "." + p))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("sign failed: %v", err)
	}
	tok := h + "." + p + "." + base64.RawURLEncoding.EncodeToString(sig)

	sk, err := VerifyRS256JWT(tok, pub, "https://idp.example.com")
	if err != nil || sk.TenantID != "enterprise-1" || sk.Role != RoleAdmin {
		t.Fatalf("VerifyRS256JWT failed: %+v err=%v", sk, err)
	}
	if _, err := VerifyRS256JWT(tok, pub, "https://wrong.example.com"); err == nil {
		t.Fatalf("expected issuer mismatch to fail")
	}
}
