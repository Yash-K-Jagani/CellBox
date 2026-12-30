package vault

import (
	"errors"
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

// Store holds scoped secrets and scrubs secret values from sandbox outputs.
type Store struct {
	mu      sync.RWMutex
	secrets map[string]entry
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
	return nil
}

// Scrub replaces any known secret value in text with [REDACTED:<NAME>].
func (s *Store) Scrub(text string) string {
	if text == "" {
		return text
	}
	s.mu.RLock()
	if len(s.secrets) == 0 {
		s.mu.RUnlock()
		return text
	}
	pairs := make([]struct{ name, val string }, 0, len(s.secrets))
	for k, e := range s.secrets {
		pairs = append(pairs, struct{ name, val string }{name: k, val: e.value})
	}
	s.mu.RUnlock()

	for _, p := range pairs {
		if p.val != "" && strings.Contains(text, p.val) {
			text = strings.ReplaceAll(text, p.val, "[REDACTED:"+p.name+"]")
		}
	}
	return text
}
