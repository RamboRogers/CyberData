// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package mcpserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"github.com/RamboRogers/cyberdata/v2/internal/policy"
)

const (
	keysFile     = "mcp-keys.json"
	maxKeysBytes = 1 << 20
)

var managedID = regexp.MustCompile(`^key_[a-f0-9]{32}$`)

// Only read-only keys can be persisted. In particular there is no field
// that a managed credential can set to acquire model management tools.
type storedKey struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	AllowedRoots []string `json:"allowed_roots"`
	Digest       string   `json:"sha256"`
}

func (ring *Keyring) read() ([]byte, error) {
	f, info, err := policy.SafeOpenFile(ring.dir, keysFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if !privateKeysFile(f, info) {
		return nil, errors.New("MCP keys file must be private to the service account")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxKeysBytes+1))
	if err != nil || len(data) > maxKeysBytes || len(data) == 0 {
		return nil, errors.New("invalid MCP keys file")
	}
	return data, nil
}

func (ring *Keyring) load() error {
	data, err := ring.read()
	if err != nil {
		return fmt.Errorf("read %s: %w", keysFile, err)
	}
	ring.fileHash = sha256.Sum256(data)
	if data == nil {
		return nil
	}
	var keys []storedKey
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&keys) != nil || keys == nil || dec.Decode(new(any)) != io.EOF {
		return errors.New("invalid mcp-keys.json")
	}
	for i, k := range keys {
		digest, err := hex.DecodeString(k.Digest)
		if err != nil || len(digest) != sha256.Size || !managedID.MatchString(k.ID) {
			return fmt.Errorf("invalid mcp-keys.json entry %d", i+1)
		}
		if err := ring.add(Key{ID: k.ID, Name: k.Name, AllowedRoots: k.AllowedRoots, Managed: true}, [sha256.Size]byte(digest)); err != nil {
			return fmt.Errorf("invalid mcp-keys.json entry %d: %w", i+1, err)
		}
	}
	return nil
}

func (ring *Keyring) commit(next []httpAccess) error {
	keys := make([]storedKey, 0, len(next))
	for _, e := range next {
		if e.key.Managed {
			keys = append(keys, storedKey{e.key.ID, e.key.Name, e.key.AllowedRoots, hex.EncodeToString(e.digest[:])})
		}
	}
	data, err := json.Marshal(keys)
	if err != nil || len(data) > maxKeysBytes {
		return errors.New("MCP keys exceed the 1 MiB storage limit")
	}
	prev, err := ring.read()
	if err != nil || sha256.Sum256(prev) != ring.fileHash {
		return fmt.Errorf("%w. The keys file changed or is unreadable", ErrKeyStore)
	}
	path := filepath.Join(ring.dir, keysFile)
	tmp, err := newKeysFile(path + "." + randomHex(12))
	if err != nil {
		return ErrKeyStore
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err != nil || closeErr != nil {
		return ErrKeyStore
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return ErrKeyStore
	}
	// Renaming commits the update. Also flush the directory where supported.
	if dir, e := os.Open(ring.dir); e == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	ring.entries = next
	ring.fileHash = sha256.Sum256(data)
	return nil
}
