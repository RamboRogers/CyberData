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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/indexer"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func testKeyring(t *testing.T) *Keyring {
	t.Helper()
	cfg := config.Defaults()
	cfg.StateDir = t.TempDir()
	cfg.HTTPMCP = config.HTTPMCPConfig{Enabled: true, ManagedKeys: true}
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, id := range []string{"home", "work"} {
		if _, err := db.AddRoot(t.Context(), id, t.TempDir(), id, "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	mc := models.NewClient()
	ring, err := NewKeyring(service.New(db, mc, indexer.NewEngine(db, mc, cfg, nil), cfg), "")
	if err != nil {
		t.Fatal(err)
	}
	return ring
}

func testKeyRequest(t *testing.T, ring *Keyring, token string, want int, rpc string) string {
	t.Helper()
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,`+rpc+`}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	ring.ServeHTTP(w, req)
	if w.Code != want {
		t.Fatalf("MCP HTTP status %d, want %d", w.Code, want)
	}
	return w.Body.String()
}

func TestManagedMCPKeys(t *testing.T) {
	ring := testKeyring(t)
	const tools = `"method":"tools/list","params":{}`
	const status = `"method":"tools/call","params":{"name":"get_index_status","arguments":{}}`
	check := func(token, root string) {
		t.Helper()
		body := testKeyRequest(t, ring, token, 200, status)
		var outcome struct {
			Result struct {
				Status service.IndexStatus `json:"structuredContent"`
			}
		}
		if json.Unmarshal([]byte(body), &outcome) != nil || len(outcome.Result.Status.Roots) != 1 || outcome.Result.Status.Roots[0].RootID != root {
			t.Fatal("client was not restricted to", root, body)
		}
	}
	restart := func() {
		t.Helper()
		var err error
		ring, err = NewKeyring(ring.svc, "")
		if err != nil {
			t.Fatal(err)
		}
	}
	if keys := ring.List(); keys == nil || len(keys) != 0 {
		t.Fatalf("expected an empty list, got %#v", keys)
	}
	testKeyRequest(t, ring, strings.Repeat("a", 64), 401, tools)
	scope := []string{"home"}
	key, first, err := ring.Create("  Laptop  ", scope)
	if err != nil || key.Operator || !key.Managed || key.Name != "Laptop" || !bearerKey.MatchString(first) {
		t.Fatal("invalid created key", err)
	}
	scope[0] = "work"
	key.AllowedRoots[0] = "work"
	ring.List()[0].AllowedRoots[0] = "work"
	check(first, "home")
	if body := testKeyRequest(t, ring, first, 200, tools); strings.Contains(body, "model_profile") || strings.Contains(body, "get_model_config") || !strings.Contains(body, "search_files") {
		t.Error("incorrect tools")
	}
	path := filepath.Join(ring.dir, keysFile)
	info, err := os.Stat(path)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("insecure key file", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256([]byte(first))
	digest := hex.EncodeToString(h[:])
	list, err := json.Marshal(ring.List())
	if err != nil || bytes.Contains(raw, []byte(first)) || !bytes.Contains(raw, []byte(digest)) || bytes.Contains(list, []byte(digest)) || bytes.Contains(list, []byte(first)) {
		t.Fatal("incorrect key redaction")
	}
	restart()
	check(first, "home")
	if err := ring.Update(key.ID, scope); err != nil {
		t.Fatal(err)
	}
	scope[0] = "home"
	check(first, "work")
	second, err := ring.Rotate(key.ID)
	if err != nil || second == first || !bearerKey.MatchString(second) {
		t.Fatal("rotation failed", err)
	}
	testKeyRequest(t, ring, first, 401, tools)
	check(second, "work")
	restart()
	testKeyRequest(t, ring, first, 401, tools)
	check(second, "work")
	if err := ring.Revoke(key.ID); err != nil {
		t.Fatal(err)
	}
	testKeyRequest(t, ring, second, 401, tools)
	restart()
	if len(ring.List()) != 0 {
		t.Fatal("revoked key reappeared after restart")
	}
	testKeyRequest(t, ring, second, 401, tools)
}

func TestMCPKeySeparationAndValidation(t *testing.T) {
	ring := testKeyring(t)
	key, token, err := ring.Create("Laptop", []string{"home"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewKeyring(ring.svc, token); err == nil || strings.Contains(err.Error(), token) {
		t.Fatal("admin and managed key collision")
	}
	for _, name := range []string{"", " laptop ", "YAML search", "bad\x00name", "bad\u202ename", strings.Repeat("x", 65)} {
		if _, value, err := ring.Create(name, []string{"work"}); err == nil || value != "" {
			t.Errorf("accepted %q", name)
		}
	}
	for _, roots := range [][]string{nil, {}, {"home", "home"}, {"  "}, {" home"}, {"h\nome"}} {
		if _, value, err := ring.Create("Phone", roots); err == nil || value != "" {
			t.Errorf("created with invalid roots %v", roots)
		}
		if err := ring.Update(key.ID, roots); err == nil {
			t.Errorf("updated with invalid roots %v", roots)
		}
	}
	cfg := &ring.svc.Config.HTTPMCP
	cfg.AuthToken = token
	cfg.AllowedRoots = []string{"work"}
	if _, err := NewKeyring(ring.svc, ""); err == nil || strings.Contains(err.Error(), token) {
		t.Fatal("managed and configured key collision")
	}
	cfg.AuthToken = strings.Repeat("a", 64)
	cfg.OperatorToken = strings.Repeat("b", 64)
	for _, admin := range []string{cfg.AuthToken, cfg.OperatorToken} {
		if _, err := NewKeyring(ring.svc, admin); err == nil || strings.Contains(err.Error(), admin) {
			t.Fatal("admin and configured key collision")
		}
	}
	ring, err = NewKeyring(ring.svc, "")
	if err != nil || len(ring.List()) != 3 {
		t.Fatal(err)
	}
	for _, k := range ring.List() {
		if k.Managed {
			continue
		}
		if err := ring.Update(k.ID, []string{"home"}); !errors.Is(err, ErrKeyNotFound) {
			t.Error("managed YAML key update", err)
		}
		if value, err := ring.Rotate(k.ID); value != "" || !errors.Is(err, ErrKeyNotFound) {
			t.Error("managed YAML key rotation", err)
		}
		if err := ring.Revoke(k.ID); !errors.Is(err, ErrKeyNotFound) {
			t.Error("managed YAML key deletion", err)
		}
	}
	cfg.ManagedKeys = false
	ring, err = NewKeyring(ring.svc, "")
	if err != nil || len(ring.List()) != 2 {
		t.Fatal(err)
	}
	if _, _, err := ring.Create("Phone", []string{"work"}); !errors.Is(err, ErrManagedKeysDisabled) {
		t.Error("disabled management", err)
	}
	testKeyRequest(t, ring, token, http.StatusUnauthorized, `"method":"tools/list"`)
}

func TestManagedKeyFileSafety(t *testing.T) {
	ring := testKeyring(t)
	key, token, err := ring.Create("Desktop", []string{"home"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(ring.dir, keysFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := NewKeyring(ring.svc, ""); err == nil {
			t.Fatal("public file accepted")
		}
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, data := range [][]byte{nil, []byte("null"), []byte("[{}]"), append(raw, []byte("[]")...), bytes.Replace(raw, []byte(`"id":`), []byte(`"operator":true,"id":`), 1)} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := NewKeyring(ring.svc, ""); err == nil {
			t.Error("accepted malformed key file")
		}
	}
	if value, err := ring.Rotate(key.ID); value != "" || err == nil {
		t.Fatal("published failed rotation")
	}
	if err := ring.Revoke(key.ID); err == nil {
		t.Fatal("overwrote modified key file")
	}
	testKeyRequest(t, ring, token, 200, `"method":"tools/list","params":{}`)
	if runtime.GOOS != "windows" {
		if err := os.Rename(path, path+".bak"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path+".bak", path); err != nil {
			t.Fatal(err)
		}
		if _, err := NewKeyring(ring.svc, ""); err == nil {
			t.Fatal("followed key file link")
		}
	}
}

func TestManagedKeyConcurrentChanges(t *testing.T) {
	ring := testKeyring(t)
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			key, token, err := ring.Create(fmt.Sprintf("Agent %d", i), []string{"home"})
			if err != nil {
				t.Error(err)
				return
			}
			if ring.authenticate([]string{"Bearer " + token}) == nil {
				t.Error("issued key unavailable")
			}
			ring.List()
			if err := ring.Update(key.ID, []string{"work"}); err != nil {
				t.Error(err)
			}
			if i%2 == 0 {
				if err := ring.Revoke(key.ID); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	reloaded, err := NewKeyring(ring.svc, "")
	if err != nil || len(reloaded.List()) != 3 {
		t.Fatal("lost updates", err)
	}
}
