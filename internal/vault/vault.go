package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
)

var ErrSecretNotFound = errors.New("secret not found")

// SecretMeta describes a stored secret without exposing its raw value.
type SecretMeta struct {
	Name      string    `json:"name"`
	Domains   []string  `json:"domains,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type entry struct {
	meta  SecretMeta
	value string
}

type secretPair struct {
	name string
	val  string
}

// Store holds scoped secrets and scrubs secret values from sandbox outputs.
type Store struct {
	mu      sync.RWMutex
	secrets map[string]entry
	pairs   []secretPair
	key     []byte // optional 32-byte AES-256 key
}

func (s *Store) rebuildPairsLocked() {
	if len(s.secrets) == 0 {
		s.pairs = nil
		return
	}
	pairs := make([]secretPair, 0, len(s.secrets))
	for k, e := range s.secrets {
		if e.value != "" {
			pairs = append(pairs, secretPair{name: k, val: e.value})
		}
	}
	s.pairs = pairs
}

// EnableEncryption configures AES-256-GCM key derivation from passphrase.
func (s *Store) EnableEncryption(passphrase string) {
	sum := sha256.Sum256([]byte(passphrase))
	s.mu.Lock()
	s.key = sum[:]
	s.mu.Unlock()
}

// ExportEncrypted serializes and encrypts all stored secrets using AES-256-GCM.
func (s *Store) ExportEncrypted() ([]byte, error) {
	s.mu.RLock()
	key := s.key
	snap := make(map[string]struct {
		Meta  SecretMeta `json:"meta"`
		Value string     `json:"value"`
	}, len(s.secrets))
	for k, e := range s.secrets {
		snap[k] = struct {
			Meta  SecretMeta `json:"meta"`
			Value string     `json:"value"`
		}{Meta: e.meta, Value: e.value}
	}
	s.mu.RUnlock()

	if len(key) != 32 {
		return nil, errors.New("vault encryption key not enabled")
	}
	plain, err := json.Marshal(snap)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plain, nil), nil
}

// ImportEncrypted decrypts and loads secrets exported via ExportEncrypted.
func (s *Store) ImportEncrypted(blob []byte) error {
	s.mu.RLock()
	key := s.key
	s.mu.RUnlock()
	if len(key) != 32 {
		return errors.New("vault encryption key not enabled")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	ns := gcm.NonceSize()
	if len(blob) < ns {
		return errors.New("ciphertext too short")
	}
	plain, err := gcm.Open(nil, blob[:ns], blob[ns:], nil)
	if err != nil {
		return err
	}
	var snap map[string]struct {
		Meta  SecretMeta `json:"meta"`
		Value string     `json:"value"`
	}
	if err := json.Unmarshal(plain, &snap); err != nil {
		return err
	}
	s.mu.Lock()
	for k, item := range snap {
		s.secrets[k] = entry{meta: item.Meta, value: item.Value}
	}
	s.mu.Unlock()
	return nil
}

// NewStore creates an in-memory Secret Vault.
func NewStore() *Store {
	return &Store{
		secrets: make(map[string]entry),
	}
}

// Set stores or updates a named secret.
func (s *Store) Set(name, value string, domains []string) error {
	name = strings.TrimSpace(name)
	if name == "" || value == "" {
		return errors.New("secret name and value are required")
	}
	s.mu.Lock()
	s.secrets[name] = entry{
		meta: SecretMeta{
			Name:      name,
			Domains:   append([]string(nil), domains...),
			CreatedAt: time.Now().UTC(),
		},
		value: value,
	}
	s.rebuildPairsLocked()
	s.mu.Unlock()
	return nil
}

// Get returns the raw secret value for internal injection.
func (s *Store) Get(name string) (string, error) {
	s.mu.RLock()
	e, ok := s.secrets[name]
	s.mu.RUnlock()
	if !ok {
		return "", ErrSecretNotFound
	}
	return e.value, nil
}

// List returns secret metadata without exposing raw values.
func (s *Store) List() []SecretMeta {
	s.mu.RLock()
	out := make([]SecretMeta, 0, len(s.secrets))
	for _, e := range s.secrets {
		out = append(out, e.meta)
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Delete removes a secret by name.
func (s *Store) Delete(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.secrets[name]; !ok {
		return ErrSecretNotFound
	}
	delete(s.secrets, name)
	s.rebuildPairsLocked()
	return nil
}

// Scrub replaces any known secret value in text with [REDACTED:<NAME>] with zero allocations on clean outputs.
func (s *Store) Scrub(text string) string {
	if text == "" {
		return text
	}
	s.mu.RLock()
	pairs := s.pairs
	s.mu.RUnlock()
	if len(pairs) == 0 {
		return text
	}
	for i := range pairs {
		if strings.Contains(text, pairs[i].val) {
			text = strings.ReplaceAll(text, pairs[i].val, "[REDACTED:"+pairs[i].name+"]")
		}
	}
	return text
}
