// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package web

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/agentsetup"
	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/service"
)

func TestLocalAgentSetup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HERMES_HOME", "")
	t.Setenv("CYBERDATA_STATE_DIR", t.TempDir())
	t.Setenv("CYBERDATA_SOCKET", "")
	cfg := config.Defaults()
	srv := NewServer(service.New(nil, nil, nil, cfg))
	mux := srv.Handler()
	const base = "http://127.0.0.1:8766/api/agents/"
	const input = `{"client":"hermes","profile":"default"}`
	request := func(action, body string) *http.Request {
		req := httptest.NewRequest("POST", base+action, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:54321"
		req.Header.Set("Origin", "http://127.0.0.1:8766")
		req.AddCookie(&http.Cookie{Name: "cyberdata_session", Value: srv.sessionVal})
		req.Header.Set("X-CyberData-CSRF", srv.csrfToken)
		return req
	}
	call := func(r *http.Request, want int) []byte {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		if rec.Code != want || bytes.Contains(rec.Body.Bytes(), []byte("private-value")) {
			t.Fatalf("%s returned %d, expected %d or disclosed private data", r.URL.Path, rec.Code, want)
		}
		return rec.Body.Bytes()
	}
	for _, action := range []string{"status", "install", "remove", "test"} {
		req := request(action, input)
		req.Header.Del("X-CyberData-CSRF")
		call(req, 403)
		req = request(action, input)
		req.Header.Set("Origin", "https://elsewhere.test")
		call(req, 403)
		req = request(action, input)
		req.RemoteAddr = "192.0.2.1:4444"
		call(req, 403)
		req = request(action, input)
		req.Host = "elsewhere.test"
		req.Header.Del("Origin")
		call(req, 403)
	}
	call(request("install", input+" {}"), 400)
	call(request("install", `{"client":"hermes","path":"other"}`), 400)
	call(request("install", `{"client":"hermes","profile":"../escape"}`), 409)
	call(request("status", input), 200)
	dir := filepath.Join(home, ".hermes")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("read-only or rejected requests wrote to HOME")
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("token: private-value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SOUL.md"), []byte("private-value"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"install", "status", "remove"} {
		var got agentsetup.Status
		if err := json.Unmarshal(call(request(action, input), 200), &got); err != nil || got.Version != agentsetup.Version || got.Managed != (action != "remove") {
			t.Fatalf("unexpected %s response", action)
		}
	}
	download := func(name string) []byte {
		req := httptest.NewRequest("GET", base+name, nil)
		req.RemoteAddr = "127.0.0.1:54321"
		return call(req, 200)
	}
	raw := download("SKILL.md")
	zipped := download("cyberdata-search.zip")
	z, err := zip.NewReader(bytes.NewReader(zipped), int64(len(zipped)))
	if err != nil || len(z.File) != 1 || z.File[0].Name != "cyberdata-search/SKILL.md" {
		t.Fatal("invalid portable skill bundle")
	}
	f, err := z.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil || !bytes.Equal(b, raw) || !bytes.Equal(b, agentsetup.Skill) {
		t.Fatal("skill preview or ZIP differs from the installed skill")
	}
}
