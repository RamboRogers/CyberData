// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/indexer"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func newLocalWebFixture(t *testing.T) (*Server, *service.Service, string) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg, mc := config.Defaults(), models.NewClient()
	eng := indexer.NewEngine(st, mc, cfg, nil)
	svc := service.New(st, mc, eng, cfg)
	root, err := st.AddRoot(t.Context(), "r", t.TempDir(), "Docs", "", "test")
	if err != nil {
		t.Fatal(err)
	}
	return NewServer(svc), svc, root.AbsolutePath
}

func localOperatorRequest(s *Server, method, target, body string) *http.Request {
	r := httptest.NewRequest(method, "http://127.0.0.1:8766"+target, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:54321"
	r.Header.Set("Origin", "http://127.0.0.1:8766")
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(&http.Cookie{Name: "cyberdata_session", Value: s.sessionVal})
	r.Header.Set("X-CyberData-CSRF", s.csrfToken)
	return r
}

func TestReconnectAndBrowsePermissionEndpoints(t *testing.T) {
	srv, svc, dir := newLocalWebFixture(t)
	h := srv.Handler()

	// Unknown root returns 404.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, localOperatorRequest(srv, http.MethodPost, "/api/folders/missing/reconnect", "{}"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing root reconnect returned %d, want 404", rec.Code)
	}

	// Simulate mount mismatch then recover via HTTP endpoint.
	if err := svc.Store.ReconnectRoot(t.Context(), "r", "dev:old", "test"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Engine.ScanRoot(t.Context(), "r", "manual"); err == nil {
		t.Fatal("expected mount_changed error")
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, localOperatorRequest(srv, http.MethodPost, "/api/folders/r/reconnect", "{}"))
	if rec.Code != http.StatusOK {
		t.Fatalf("reconnect returned %d (%s), want 200", rec.Code, rec.Body.String())
	}

	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		locked := filepath.Join(dir, "locked")
		if err := os.Mkdir(locked, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, localOperatorRequest(srv, http.MethodGet, "/api/fs/browse?path="+url.QueryEscape(locked), ""))
		var payload map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &payload)
		if rec.Code != http.StatusForbidden || payload["error_code"] != "root_permission_denied" {
			t.Fatalf("browse locked returned %d %+v, want 403 root_permission_denied", rec.Code, payload)
		}
	}

	// Remote admin server must reject local privacy settings shortcut.
	token := randHex(32)
	remote := NewRemoteServer(svc, token)
	rh := remote.Handler()
	cookie, csrf := adminLogin(t, rh, token)
	checkAdminResponse(t, rh, adminRequest(http.MethodPost, "/api/system/privacy-settings", "{}", cookie, csrf), http.StatusForbidden)
}
