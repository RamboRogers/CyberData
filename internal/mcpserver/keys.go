// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package mcpserver

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/RamboRogers/cyberdata/v2/internal/service"
)

var (
	ErrManagedKeysDisabled = errors.New("enable http_mcp.managed_keys to manage keys in the dashboard")
	ErrKeyNotFound         = errors.New("managed MCP key not found")
	ErrKeyStore            = errors.New("could not save MCP keys. Check the service account's state directory and permissions")
)

// Key is safe to return to administrators. Digests stay inside the keyring.
type Key struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	AllowedRoots []string `json:"allowed_roots"`
	Managed      bool     `json:"managed"`
	Operator     bool     `json:"operator"`
}

// Keyring is the single access policy for one daemon's MCP listener.
// The daemon's exclusive state lock excludes other writers on disk.
type Keyring struct {
	svc         *service.Service
	adminDigest [sha256.Size]byte
	dir         string
	mu          sync.RWMutex
	fileHash    [sha256.Size]byte
	entries     []httpAccess
}

func NewKeyring(svc *service.Service, adminToken string) (*Keyring, error) {
	cfg := svc.Config.HTTPMCP
	if !cfg.Enabled {
		return nil, errors.New("HTTP MCP is disabled")
	}
	ring := &Keyring{svc: svc, adminDigest: sha256.Sum256([]byte(adminToken))}
	if err := ring.configuredKeys(); err != nil {
		return nil, err
	}
	if cfg.ManagedKeys {
		dir, err := filepath.Abs(svc.Config.StateDir)
		if err != nil || svc.Config.StateDir == "" {
			return nil, errors.New("managed MCP keys require a state directory")
		}
		ring.dir = dir
		if err := ring.load(); err != nil {
			return nil, err
		}
	} else if len(ring.entries) == 0 {
		return nil, errors.New("configure auth_token_env, clients or managed_keys to enable authenticated MCP")
	}
	return ring, nil
}

// An empty scope means unrestricted access for the local service. Never
// accept that from a file, administrator or configured HTTP credential.
func checkScope(roots []string) error {
	if len(roots) == 0 {
		return errors.New("allowed_roots must contain at least one folder ID")
	}
	seen := make(map[string]bool, len(roots))
	for _, id := range roots {
		if id == "" || strings.TrimSpace(id) != id || !utf8.ValidString(id) || strings.IndexFunc(id, unicode.IsControl) >= 0 || seen[id] {
			return errors.New("invalid or repeated folder ID in allowed_roots")
		}
		seen[id] = true
	}
	return nil
}

func (ring *Keyring) validate(key Key, digest [sha256.Size]byte) error {
	if digest == ring.adminDigest {
		return errors.New("the administrator sign-in key and MCP keys must be different")
	}
	if err := checkScope(key.AllowedRoots); err != nil {
		return err
	}
	if key.Managed && (key.Name == "" || utf8.RuneCountInString(key.Name) > 64 || !utf8.ValidString(key.Name) ||
		strings.IndexFunc(key.Name, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 ||
		strings.Join(strings.Fields(key.Name), " ") != key.Name || strings.HasPrefix(strings.ToLower(key.Name), "yaml ")) {
		return errors.New("use 1–64 printable characters for the key name. The YAML prefix is reserved")
	}
	for _, entry := range ring.entries {
		if entry.digest == digest || entry.key.ID == key.ID {
			return errors.New("duplicate MCP key")
		}
		if strings.EqualFold(entry.key.Name, key.Name) {
			return errors.New("an MCP key with this name already exists")
		}
	}
	return nil
}

// add is only used during startup, before publishing the ring to listeners.
func (ring *Keyring) add(key Key, digest [sha256.Size]byte) error {
	if err := ring.validate(key, digest); err != nil {
		return err
	}
	key.AllowedRoots = slices.Clone(key.AllowedRoots)
	ring.entries = append(ring.entries, ring.access(key, digest))
	return nil
}

func (ring *Keyring) List() []Key {
	ring.mu.RLock()
	defer ring.mu.RUnlock()
	keys := make([]Key, len(ring.entries))
	for i, entry := range ring.entries {
		keys[i] = entry.key
		keys[i].AllowedRoots = slices.Clone(entry.key.AllowedRoots)
	}
	return keys
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (ring *Keyring) Create(name string, roots []string) (Key, string, error) {
	ring.mu.Lock()
	defer ring.mu.Unlock()
	if ring.dir == "" {
		return Key{}, "", ErrManagedKeysDisabled
	}
	key := Key{ID: "key_" + randomHex(16), Name: strings.Join(strings.Fields(name), " "), AllowedRoots: slices.Clone(roots), Managed: true}
	token := randomHex(32)
	digest := sha256.Sum256([]byte(token))
	if err := ring.validate(key, digest); err != nil {
		return Key{}, "", err
	}
	if err := ring.commit(append(slices.Clip(ring.entries), ring.access(key, digest))); err != nil {
		return Key{}, "", err
	}
	key.AllowedRoots = slices.Clone(key.AllowedRoots)
	return key, token, nil
}

func (ring *Keyring) Update(id string, roots []string) error {
	return ring.change(id, func(entry *httpAccess) error {
		if err := checkScope(roots); err != nil {
			return err
		}
		entry.key.AllowedRoots = slices.Clone(roots)
		*entry = ring.access(entry.key, entry.digest)
		return nil
	})
}

func (ring *Keyring) Rotate(id string) (string, error) {
	token := randomHex(32)
	err := ring.change(id, func(entry *httpAccess) error {
		entry.digest = sha256.Sum256([]byte(token))
		return nil
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

func (ring *Keyring) Revoke(id string) error {
	return ring.change(id, nil)
}

// Apply to a copy, then publish only after a successful file replacement.
// A nil change revokes the key. YAML entries are immutable.
func (ring *Keyring) change(id string, change func(*httpAccess) error) error {
	ring.mu.Lock()
	defer ring.mu.Unlock()
	if ring.dir == "" {
		return ErrManagedKeysDisabled
	}
	for i, entry := range ring.entries {
		if entry.key.ID == id && entry.key.Managed {
			next := slices.Clone(ring.entries)
			if change == nil {
				next = slices.Delete(next, i, i+1)
			} else if err := change(&next[i]); err != nil {
				return err
			}
			return ring.commit(next)
		}
	}
	return ErrKeyNotFound
}
