package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	RoleAdmin    = "admin"
	RoleOperator = "operator"
	RoleReadOnly = "readonly"
)

var (
	ErrUnauthorized = errors.New("unauthorized")
	ErrForbidden    = errors.New("forbidden: insufficient role")
)

// ScopedKey represents a tenant-scoped API key and its RBAC role.
type ScopedKey struct {
	ID           string    `json:"id"`
	TenantID     string    `json:"tenant_id"`
	Role         string    `json:"role"`
	MaxSandboxes int       `json:"max_sandboxes,omitempty"`
	TokenHash    string    `json:"-"`
	CreatedAt    time.Time `json:"created_at"`
}

// KeyStore manages API keys and authenticates/authorizes HTTP requests.
type KeyStore struct {
	mu          sync.RWMutex
	keysByHash  map[string]ScopedKey
	keysByID    map[string]ScopedKey
	legacyToken string
	jwtSecret   string
}

// NewKeyStore creates a KeyStore.
func NewKeyStore() *KeyStore {
	return &KeyStore{
		keysByHash: make(map[string]ScopedKey),
		keysByID:   make(map[string]ScopedKey),
	}
}

// SetLegacyAdminToken configures a static admin bearer token (e.g. from --api-key).
func (ks *KeyStore) SetLegacyAdminToken(token string) {
	ks.mu.Lock()
	ks.legacyToken = token
	ks.mu.Unlock()
}

// SetJWTSecret configures an HS256 JWT signing secret for SSO/OIDC bearer tokens.
func (ks *KeyStore) SetJWTSecret(secret string) {
	ks.mu.Lock()
	ks.jwtSecret = secret
	ks.mu.Unlock()
}

// Enabled returns true if a legacy token, JWT secret, or at least one scoped key is configured.
func (ks *KeyStore) Enabled() bool {
	ks.mu.RLock()
	defer ks.mu.RUnlock()
	return ks.legacyToken != "" || ks.jwtSecret != "" || len(ks.keysByHash) > 0
}

// CreateKey issues a new scoped API key and returns (metadata, rawToken).
func (ks *KeyStore) CreateKey(tenantID, role string, maxSandboxes int) (ScopedKey, string, error) {
	switch role {
	case RoleAdmin, RoleOperator, RoleReadOnly:
	case "":
		role = RoleOperator
	default:
		return ScopedKey{}, "", fmt.Errorf("invalid role %q (must be admin, operator, or readonly)", role)
	}
	if tenantID == "" {
		tenantID = "default"
	}

	rawToken := "cbk_" + randomHex(16)
	h := hashToken(rawToken)
	sk := ScopedKey{
		ID:           "key-" + randomHex(4),
		TenantID:     tenantID,
		Role:         role,
		MaxSandboxes: maxSandboxes,
		TokenHash:    h,
		CreatedAt:    time.Now(),
	}

	ks.mu.Lock()
	ks.keysByHash[h] = sk
	ks.keysByID[sk.ID] = sk
	ks.mu.Unlock()
	return sk, rawToken, nil
}

// ListKeys returns all registered scoped keys (without token hashes).
func (ks *KeyStore) ListKeys() []ScopedKey {
	ks.mu.RLock()
	defer ks.mu.RUnlock()
	out := make([]ScopedKey, 0, len(ks.keysByID))
	for _, k := range ks.keysByID {
		out = append(out, k)
	}
	return out
}

// RevokeKey deletes a scoped key by ID.
func (ks *KeyStore) RevokeKey(id string) bool {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	sk, ok := ks.keysByID[id]
	if !ok {
		return false
	}
	delete(ks.keysByID, id)
	delete(ks.keysByHash, sk.TokenHash)
	return true
}

// Authenticate validates the Authorization: Bearer <token> header.
func (ks *KeyStore) Authenticate(authHeader string) (ScopedKey, error) {
	if !ks.Enabled() {
		return ScopedKey{TenantID: "default", Role: RoleAdmin}, nil
	}
	if !strings.HasPrefix(authHeader, "Bearer ") {
		return ScopedKey{}, ErrUnauthorized
	}
	token := strings.TrimPrefix(authHeader, "Bearer ")

	ks.mu.RLock()
	legacy := ks.legacyToken
	ks.mu.RUnlock()
	if legacy != "" && subtle.ConstantTimeCompare([]byte(token), []byte(legacy)) == 1 {
		return ScopedKey{ID: "legacy-admin", TenantID: "default", Role: RoleAdmin}, nil
	}

	h := hashToken(token)
	ks.mu.RLock()
	sk, ok := ks.keysByHash[h]
	jwtSec := ks.jwtSecret
	ks.mu.RUnlock()
	if !ok {
		if jwtSec != "" {
			if jwtSK, jErr := VerifyHS256JWT(token, jwtSec); jErr == nil {
				return jwtSK, nil
			}
		}
		return ScopedKey{}, ErrUnauthorized
	}
	return sk, nil
}

// Authorize checks whether a ScopedKey's role may perform the given HTTP method and path.
func Authorize(sk ScopedKey, method, path string) error {
	if sk.Role == RoleAdmin {
		return nil
	}
	if strings.HasPrefix(path, "/v1/auth/") || path == "/v1/policy" && method != http.MethodGet || strings.HasPrefix(path, "/v1/webhooks") && method != http.MethodGet {
		return ErrForbidden
	}
	if sk.Role == RoleReadOnly && method != http.MethodGet {
		return ErrForbidden
	}
	return nil
}

func hashToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
