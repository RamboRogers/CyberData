// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/service"
)

const (
	adminCookie   = "__Host-cyberdata-admin"
	sessionLife   = 8 * time.Hour
	maxSessions   = 64
	loginAttempts = 8
	maxPeers      = 512
)

var errSignIn = errors.New("sign in to administer CyberData")

type adminSession struct {
	id, host, csrf string
	expires        time.Time
}

type loginFailures struct {
	until time.Time
	count int
}

type adminAuth struct {
	digest [sha256.Size]byte

	mu       sync.Mutex
	sessions map[string]adminSession
	failures map[string]loginFailures
}

// NewRemoteServer uses a separate HTTPS-only authentication boundary even
// when the request happens to come from the local host. The caller validates
// that the administrator's key is strong and distinct from every MCP key.
func NewRemoteServer(svc *service.Service, adminToken string) *Server {
	return &Server{svc: svc, admin: &adminAuth{
		digest:   sha256.Sum256([]byte(adminToken)),
		sessions: make(map[string]adminSession),
		failures: make(map[string]loginFailures),
	}}
}

type adminContextKey struct{}

func remoteSession(r *http.Request) (adminSession, bool) {
	session, ok := r.Context().Value(adminContextKey{}).(adminSession)
	return session, ok
}

func (a *adminAuth) lookup(r *http.Request) (adminSession, bool) {
	cookies := r.CookiesNamed(adminCookie)
	if len(cookies) != 1 {
		return adminSession{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	session, ok := a.sessions[cookies[0].Value]
	if ok && !time.Now().Before(session.expires) {
		delete(a.sessions, session.id)
		return adminSession{}, false
	}
	return session, ok && session.host == r.Host
}

// protect wraps the entire remote mux. The only public handlers are sign-in
// and the exact static assets needed to display it.
func (a *adminAuth) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; object-src 'none'; form-action 'self'")
		if r.TLS == nil {
			writeErr(w, http.StatusForbidden, errors.New("remote administration requires HTTPS"))
			return
		}
		// Compare the serialized HTTPS origin directly. Forwarded headers
		// cannot change the trusted host, origin, protocol or login limits.
		origins := r.Header.Values("Origin")
		if r.Host == "" || len(origins) > 1 || len(origins) == 1 && origins[0] != "https://"+r.Host {
			writeErr(w, http.StatusForbidden, errors.New("cross-origin request denied"))
			return
		}

		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		path := r.URL.Path
		if read && (path == "/login.js" || path == "/login.css" || path == "/icon.svg" ||
			strings.HasPrefix(path, "/fonts/") && strings.HasSuffix(path, ".woff2") && !strings.Contains(path[len("/fonts/"):], "/")) {
			http.ServeFileFS(w, r, assetsFS, "assets"+path)
			return
		}
		if !read {
			if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
				writeErr(w, http.StatusForbidden, errors.New("cross-origin request denied"))
				return
			}
		}
		if r.Method == http.MethodPost && path == "/api/login" {
			a.login(w, r)
			return
		}

		session, ok := a.lookup(r)
		if !ok {
			if read && (path == "/" || path == "/index.html") {
				servePage(w, "login.html")
				return
			}
			writeErr(w, http.StatusUnauthorized, errSignIn)
			return
		}
		if !read {
			csrf := r.Header.Values("X-CyberData-CSRF")
			if len(csrf) != 1 || csrf[0] != session.csrf {
				writeErr(w, http.StatusForbidden, errors.New("invalid CSRF token"))
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), adminContextKey{}, session)))
	})
}

func (a *adminAuth) login(w http.ResponseWriter, r *http.Request) {
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if kind != "application/json" || r.URL.RawQuery != "" {
		writeErr(w, http.StatusBadRequest, errors.New("send the administrator key in a JSON request body"))
		return
	}
	var input struct {
		Token string `json:"token"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF {
		writeErr(w, http.StatusBadRequest, errors.New("invalid sign-in request"))
		return
	}
	peer, _, _ := net.SplitHostPort(r.RemoteAddr)
	session, retry := a.signIn(peer, r.Host, input.Token)
	if retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(retry/time.Second)+1))
		writeErr(w, http.StatusTooManyRequests, errors.New("too many sign-in attempts. Please wait a minute before trying again"))
		return
	}
	if session.id == "" {
		writeErr(w, http.StatusUnauthorized, errors.New("invalid administrator key"))
		return
	}
	setAdminCookie(w, session.id, int(sessionLife/time.Second))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *adminAuth) signIn(peer, host, token string) (adminSession, time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for ip, attempt := range a.failures {
		if !now.Before(attempt.until) {
			delete(a.failures, ip)
		}
	}
	attempt := a.failures[peer]
	if attempt.count >= loginAttempts {
		return adminSession{}, attempt.until.Sub(now)
	}
	digest := sha256.Sum256([]byte(token))
	if len(token) < 32 || subtle.ConstantTimeCompare(digest[:], a.digest[:]) != 1 {
		if attempt.count == 0 {
			if len(a.failures) >= maxPeers {
				return adminSession{}, time.Minute
			}
			attempt.until = now.Add(time.Minute)
		}
		attempt.count++
		a.failures[peer] = attempt
		return adminSession{}, 0
	}
	delete(a.failures, peer)

	var oldest adminSession
	for id, session := range a.sessions {
		if !now.Before(session.expires) {
			delete(a.sessions, id)
		} else if oldest.id == "" || session.expires.Before(oldest.expires) {
			oldest = session
		}
	}
	if len(a.sessions) >= maxSessions {
		delete(a.sessions, oldest.id)
	}
	session := adminSession{id: randHex(32), host: host, csrf: randHex(32), expires: now.Add(sessionLife)}
	a.sessions[session.id] = session
	return session, 0
}

func setAdminCookie(w http.ResponseWriter, id string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: adminCookie, Value: id, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

func (a *adminAuth) logout(w http.ResponseWriter, r *http.Request) {
	session, _ := remoteSession(r)
	a.mu.Lock()
	delete(a.sessions, session.id)
	a.mu.Unlock()
	setAdminCookie(w, "", -1)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
