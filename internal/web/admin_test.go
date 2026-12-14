// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/indexer"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

const testAdminOrigin = "https://nas.example:8768"

func adminRequest(method, path, body string, cookie *http.Cookie, csrf string) *http.Request {
	r := httptest.NewRequest(method, testAdminOrigin+path, strings.NewReader(body))
	r.Header.Set("Origin", testAdminOrigin)
	r.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	if csrf != "" {
		r.Header.Set("X-CyberData-CSRF", csrf)
	}
	return r
}

func checkAdminResponse(t *testing.T, h http.Handler, r *http.Request, want int) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != want {
		t.Fatalf("%s %s returned %d, want %d", r.Method, r.URL.Path, rec.Code, want)
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatal("remote dashboard must not be cached or served without a content security policy")
	}
	return rec
}

func adminLogin(t *testing.T, h http.Handler, key string) (*http.Cookie, string) {
	t.Helper()
	login := adminRequest("POST", "/api/login", `{"token":"`+key+`"}`, nil, "")
	rec := checkAdminResponse(t, h, login, http.StatusOK)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || strings.Contains(rec.Body.String(), key) {
		t.Fatal("sign-in failed or disclosed admin key")
	}
	cookie := cookies[0]
	if !strings.HasPrefix(cookie.Name, "__Host-") || !cookie.Secure || !cookie.HttpOnly || cookie.Domain != "" ||
		cookie.Path != "/" || cookie.MaxAge <= 0 || cookie.SameSite != http.SameSiteStrictMode || cookie.Value == key {
		t.Fatal("invalid remote session cookie")
	}
	rec = checkAdminResponse(t, h, adminRequest("GET", "/api/session", "", cookie, ""), http.StatusOK)
	var session struct {
		CSRF    string `json:"csrf_token"`
		Remote  bool   `json:"remote"`
		Expires int64  `json:"expires_at"`
	}
	if json.Unmarshal(rec.Body.Bytes(), &session) != nil || !session.Remote || session.CSRF == "" ||
		session.Expires <= time.Now().UnixMilli() || len(rec.Result().Cookies()) != 0 || strings.Contains(rec.Body.String(), cookie.Value) {
		t.Fatal("invalid session details")
	}
	return cookie, session.CSRF
}

func TestRemoteDashboardGate(t *testing.T) {
	token := randHex(32)
	h := NewRemoteServer(&service.Service{Config: config.Defaults()}, token).Handler()
	for _, path := range []string{"/", "/index.html"} {
		rec := checkAdminResponse(t, h, adminRequest("GET", path, "", nil, ""), http.StatusOK)
		if !strings.Contains(rec.Body.String(), "login.js") || strings.Contains(rec.Body.String(), "app.js") || len(rec.Result().Cookies()) != 0 {
			t.Error("unauthenticated index should serve only sign-in")
		}
	}
	for _, path := range []string{"/login.js", "/login.css", "/icon.svg", "/fonts/space-grotesk-400.woff2"} {
		checkAdminResponse(t, h, adminRequest("GET", path, "", nil, ""), http.StatusOK)
	}
	for _, path := range []string{"/app.js", "/healthz", "/api/session", "/api/status", "/api/fs/browse", "/api/files/id",
		"/api/agents/SKILL.md", "/api/models", "/api/folders", "/api/audit", "/api/activity", "/api/schedules", "/api/pdf/status"} {
		req := adminRequest("GET", path, "", &http.Cookie{Name: "cyberdata_session", Value: "local"}, "")
		req.Header.Set("Authorization", "Bearer "+token)
		rec := checkAdminResponse(t, h, req, http.StatusUnauthorized)
		if len(rec.Result().Cookies()) != 0 || !json.Valid(rec.Body.Bytes()) || strings.Contains(rec.Body.String(), token) {
			t.Fatal("unauthenticated response exposed a credential or was not JSON")
		}
	}
	for _, path := range []string{"/api/search", "/api/folders", "/api/files/id/read", "/api/agents/install", "/api/logout"} {
		checkAdminResponse(t, h, adminRequest("POST", path, "{}", nil, ""), http.StatusUnauthorized)
	}
	login := func() *http.Request {
		return adminRequest("POST", "/api/login", `{"token":"`+token+`"}`, nil, "")
	}
	req := login()
	req.TLS = nil
	req.Header.Set("X-Forwarded-Proto", "https")
	checkAdminResponse(t, h, req, http.StatusForbidden)
	for _, value := range []string{"", "null", "http://nas.example:8768", "https://nas.example:1234", "https://nas.example:8768/",
		"https://other.example:8768", "https://user@nas.example:8768"} {
		req := login()
		req.Header.Set("Origin", value)
		req.Header.Set("X-Forwarded-Host", "other.example:8768")
		checkAdminResponse(t, h, req, http.StatusForbidden)
	}
	req = login()
	req.Header.Add("Origin", testAdminOrigin)
	checkAdminResponse(t, h, req, http.StatusForbidden)
	req = login()
	req.Header.Del("Origin")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	checkAdminResponse(t, h, req, http.StatusForbidden)
	req = login()
	req.Header.Set("Content-Type", "text/plain")
	checkAdminResponse(t, h, req, http.StatusBadRequest)
	for _, body := range []string{`{"token":"` + token + `","invalid":true}`, `{"token":"` + token + `"} {}`, strings.Repeat(" ", 4100) + "{}"} {
		checkAdminResponse(t, h, adminRequest("POST", "/api/login", body, nil, ""), http.StatusBadRequest)
	}
}

func TestRemoteDashboardSessions(t *testing.T) {
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg, mc := config.Defaults(), models.NewClient()
	token := randHex(32)
	s := NewRemoteServer(service.New(db, mc, indexer.NewEngine(db, mc, cfg, nil), cfg), token)
	h := s.Handler()
	first, csrf := adminLogin(t, h, token)
	second, other := adminLogin(t, h, token)
	if first.Value == second.Value || csrf == other {
		t.Fatal("remote browser sessions must be independent")
	}
	rec := checkAdminResponse(t, h, adminRequest("GET", "/", "", first, ""), http.StatusOK)
	if !strings.Contains(rec.Body.String(), "app.js") || len(rec.Result().Cookies()) != 0 {
		t.Fatal("dashboard reload must not grant or refresh a session")
	}
	checkAdminResponse(t, h, adminRequest("GET", "/login.html", "", first, ""), http.StatusNotFound)
	checkAdminResponse(t, h, adminRequest("GET", "/api/status", "", first, ""), http.StatusOK)
	req := adminRequest("GET", "/api/session", "", first, "")
	req.AddCookie(second)
	checkAdminResponse(t, h, req, http.StatusUnauthorized)
	req = adminRequest("GET", "/api/session", "", first, "")
	req.Host = "other.example"
	req.Header.Del("Origin")
	checkAdminResponse(t, h, req, http.StatusUnauthorized)

	for _, path := range []string{"/api/search", "/api/folders", "/api/logout", "/api/models"} {
		for _, invalid := range []string{"", other} {
			checkAdminResponse(t, h, adminRequest("POST", path, "{}", first, invalid), http.StatusForbidden)
		}
	}
	req = adminRequest("POST", "/api/logout", "{}", first, csrf)
	req.Header.Add("X-CyberData-CSRF", other)
	checkAdminResponse(t, h, req, http.StatusForbidden)
	req = adminRequest("POST", "/api/logout", "{}", first, csrf)
	req.Header.Set("Origin", "https://other.example")
	checkAdminResponse(t, h, req, http.StatusForbidden)
	checkAdminResponse(t, h, adminRequest("POST", "/api/search", `{"query":"example","mode":"keyword"}`, first, csrf), http.StatusOK)
	const draft = `{"role":"summarizer","profile_id":"draft","model_id":"test","adapter":"openai_chat","placement":"saved","endpoint":"https://example.invalid","api_key_env":"CYBERDATA_MODEL_KEY"}`
	checkAdminResponse(t, h, adminRequest("POST", "/api/models", strings.Replace(draft, "CYBERDATA_MODEL_KEY", "HOME", 1), first, csrf), http.StatusBadRequest)
	checkAdminResponse(t, h, adminRequest("POST", "/api/models", draft, first, csrf), http.StatusCreated)

	rec = checkAdminResponse(t, h, adminRequest("POST", "/api/logout", "{}", first, csrf), http.StatusOK)
	if cookies := rec.Result().Cookies(); len(cookies) != 1 || cookies[0].MaxAge >= 0 {
		t.Fatal("sign-out must clear the cookie")
	}
	checkAdminResponse(t, h, adminRequest("GET", "/api/session", "", first, ""), http.StatusUnauthorized)
	checkAdminResponse(t, h, adminRequest("GET", "/api/session", "", second, ""), http.StatusOK)
	expired := s.admin.sessions[second.Value]
	expired.expires = time.Now().Add(-time.Second)
	s.admin.sessions[second.Value] = expired
	checkAdminResponse(t, h, adminRequest("GET", "/api/session", "", second, ""), http.StatusUnauthorized)
}

func TestRemoteDashboardNeverInheritsLocalPrivileges(t *testing.T) {
	token := randHex(32)
	h := NewRemoteServer(&service.Service{Config: config.Defaults()}, token).Handler()
	loopback := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "127.0.0.1:65432"
		r.Host = "127.0.0.1:8768"
		r.Header.Set("Origin", "https://"+r.Host)
		h.ServeHTTP(w, r)
	})
	cookie, csrf := adminLogin(t, loopback, token)
	for _, path := range []string{"/api/agents/status", "/api/agents/install", "/api/agents/remove", "/api/agents/test", "/api/files/id/reveal"} {
		checkAdminResponse(t, loopback, adminRequest("POST", path, "{}", cookie, csrf), http.StatusForbidden)
	}
}

func TestRemoteLoginThrottle(t *testing.T) {
	token := randHex(32)
	h := NewRemoteServer(&service.Service{Config: config.Defaults()}, token).Handler()
	for i := range loginAttempts + 1 {
		request := adminRequest("POST", "/api/login", `{"token":"`+randHex(32)+`"}`, nil, "")
		request.Header.Set("X-Forwarded-For", "192.0.2."+strconv.Itoa(i))
		want := http.StatusUnauthorized
		if i >= loginAttempts {
			want = http.StatusTooManyRequests
		}
		response := checkAdminResponse(t, h, request, want)
		if len(response.Result().Cookies()) != 0 || want == http.StatusTooManyRequests && response.Header().Get("Retry-After") == "" {
			t.Fatal("invalid sign-in throttle response")
		}
	}
	request := adminRequest("POST", "/api/login", `{"token":"`+token+`"}`, nil, "")
	request.RemoteAddr = "192.0.2.99:31234"
	checkAdminResponse(t, h, request, http.StatusOK)
}
