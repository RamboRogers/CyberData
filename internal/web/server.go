// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package web

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

//go:embed assets
var assetsFS embed.FS

type Server struct {
	svc        *service.Service
	csrfToken  string
	sessionVal string
	admin      *adminAuth
	access     *Access
}

func NewServer(svc *service.Service) *Server {
	return &Server{
		svc:        svc,
		csrfToken:  randHex(24),
		sessionVal: randHex(24),
	}
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Health / Liveness (unauthenticated minimal liveness)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// MCP is served exclusively on its own authenticated listener.
	mux.Handle("/mcp", http.NotFoundHandler())

	// Remote sessions can only be created by a successful sign-in.
	mux.HandleFunc("GET /api/session", s.handleSession)
	if s.admin != nil {
		mux.HandleFunc("POST /api/logout", s.admin.logout)
	}

	// Read-only API routes
	mux.HandleFunc("GET /api/status", s.handleStatus)
	mux.HandleFunc("POST /api/search", s.handleSearch)
	mux.HandleFunc("GET /api/files/{id}", s.handleInspectFile)
	mux.HandleFunc("POST /api/files/{id}/read", s.handleReadFile)
	mux.HandleFunc("POST /api/files/{id}/find", s.handleFindInFile)
	mux.HandleFunc("GET /api/folders", s.handleListFolders)
	mux.HandleFunc("GET /api/fs/browse", s.handleBrowseFS)
	mux.HandleFunc("GET /api/audit", s.handleAudit)

	// State-changing operator routes (protected by session cookie + CSRF header)
	mux.Handle("POST /api/folders", s.requireOperator(http.HandlerFunc(s.handleAddFolder)))
	mux.Handle("DELETE /api/folders/{id}", s.requireOperator(http.HandlerFunc(s.handleRemoveFolder)))
	mux.Handle("POST /api/folders/{id}/scan", s.requireOperator(http.HandlerFunc(s.handleScanFolder)))
	mux.Handle("POST /api/folders/{id}/reconnect", s.requireOperator(http.HandlerFunc(s.handleReconnectFolder)))
	mux.Handle("PUT /api/folders/{id}/check-profile", s.requireOperator(http.HandlerFunc(s.handleCheckProfile)))
	mux.Handle("POST /api/folders/{id}/permission", s.requireOperator(http.HandlerFunc(s.handleFolderPermission)))
	mux.Handle("POST /api/folders/{id}/override", s.requireOperator(http.HandlerFunc(s.handleFolderOverride)))
	mux.Handle("POST /api/folders/{id}/exclusions", s.requireOperator(http.HandlerFunc(s.handleAddExclusion)))
	mux.Handle("DELETE /api/exclusions/{id}", s.requireOperator(http.HandlerFunc(s.handleRemoveExclusion)))

	mux.Handle("POST /api/files/{id}/enrich", s.requireOperator(http.HandlerFunc(s.handleEnrichFile)))
	mux.Handle("POST /api/files/{id}/reveal", s.requireOperator(http.HandlerFunc(s.handleRevealFile)))
	mux.Handle("POST /api/system/privacy-settings", s.requireOperator(http.HandlerFunc(s.handleOpenPrivacySettings)))

	mux.Handle("POST /api/indexing/pause", s.requireOperator(http.HandlerFunc(s.handlePauseIndexing)))
	mux.Handle("POST /api/indexing/retry-dead", s.requireOperator(http.HandlerFunc(s.handleRetryDead)))
	mux.Handle("POST /api/settings/schedule", s.requireOperator(http.HandlerFunc(s.handleUpdateSchedule)))

	mux.Handle("POST /api/indexing/scan", s.requireOperator(http.HandlerFunc(s.handleScanFolder)))
	mux.Handle("POST /api/folders/{id}/stop", s.requireOperator(http.HandlerFunc(s.handleStopScan)))
	s.registerModelRoutes(mux)
	s.registerScheduleRoutes(mux)
	s.registerAgentRoutes(mux)
	s.registerActivityRoutes(mux)
	s.registerPDFRoutes(mux)
	s.registerProcessingRoutes(mux)
	s.registerAccessRoutes(mux)

	// Embedded dashboard static assets
	subFS, _ := fs.Sub(assetsFS, "assets")
	fileServer := http.FileServer(http.FS(subFS))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			if s.admin == nil {
				s.setSessionCookie(w)
			}
			servePage(w, "index.html")
			return
		}
		if r.URL.Path == "/login.html" {
			http.NotFound(w, r)
			return
		}
		fileServer.ServeHTTP(w, r)
	})

	return s.securityHeaders(mux)
}

func servePage(w http.ResponseWriter, name string) {
	data, err := assetsFS.ReadFile("assets/" + name)
	if err != nil {
		http.Error(w, "dashboard unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (s *Server) setSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     "cyberdata_session",
		Value:    s.sessionVal,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	if s.admin != nil {
		next = s.admin.protect(next)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.admin == nil && !localDashboard(r) {
			http.Error(w, "dashboard requires a loopback connection and host", http.StatusForbidden)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func localDashboard(r *http.Request) bool {
	// An authenticated remote listener on loopback is still remote. It must
	// never inherit local privileges such as installing into the host's home.
	if _, remote := remoteSession(r); remote {
		return false
	}
	peer, _, _ := net.SplitHostPort(r.RemoteAddr)
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	return net.ParseIP(peer).IsLoopback() && (host == "localhost" || net.ParseIP(host).IsLoopback())
}

func (s *Server) requireOperator(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.admin != nil {
			// The remote gate checks session, origin and CSRF for every
			// non-read method before it hands the request to this mux.
			if _, ok := remoteSession(r); !ok {
				writeErr(w, http.StatusUnauthorized, errSignIn)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		// Validate Origin if sent by browser
		if orig := r.Header.Get("Origin"); orig != "" {
			origin, err := url.Parse(orig)
			if err != nil || origin.Host != r.Host || origin.Scheme != "http" ||
				(origin.Hostname() != "127.0.0.1" && origin.Hostname() != "localhost" && origin.Hostname() != "::1") {
				writeErr(w, http.StatusForbidden, errors.New("cross-origin operator request denied"))
				return
			}
		}
		cookie, err := r.Cookie("cyberdata_session")
		csrf := r.Header.Get("X-CyberData-CSRF")
		if err != nil || cookie.Value != s.sessionVal || csrf != s.csrfToken {
			writeErr(w, http.StatusForbidden, errors.New("invalid operator session or CSRF token"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	if s.admin != nil {
		session, ok := remoteSession(r)
		if !ok {
			writeErr(w, http.StatusUnauthorized, errSignIn)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"csrf_token": session.csrf, "remote": true, "expires_at": session.expires.UnixMilli(),
		})
		return
	}
	s.setSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]string{
		"csrf_token": s.csrfToken,
	})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.svc.GetIndexStatus(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	// Only the dashboard shows the listener and the union of all key scopes.
	// Never serialize the HTTP configuration or its credential sources.
	mcp := s.svc.Config.HTTPMCP
	shared := s.sharedRoots()
	writeJSON(w, http.StatusOK, struct {
		*service.IndexStatus
		Diagnostics []models.Diagnostic `json:"model_diagnostics"`
		MCPEndpoint string              `json:"http_mcp_endpoint,omitempty"`
		MCPRoots    []string            `json:"http_mcp_roots,omitempty"`
	}{st, s.svc.Models.Diagnostics(), mcp.Endpoint(), shared})
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	var req service.SearchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	res, err := s.svc.SearchFiles(r.Context(), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleInspectFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	res, err := s.svc.InspectFile(r.Context(), id, nil)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleReadFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req service.ReadFileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	req.FileID = id
	res, err := s.svc.ReadFile(r.Context(), req)
	if err != nil {
		if errors.Is(err, store.ErrRevisionConflict) {
			writeErr(w, http.StatusConflict, err)
			return
		}
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleFindInFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req service.FindInFileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	req.FileID = id
	res, err := s.svc.FindInFile(r.Context(), req)
	if errors.Is(err, store.ErrRevisionConflict) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleEnrichFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.svc.EnrichFileNow(r.Context(), id); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "queued"})
}

func (s *Server) handleRevealFile(w http.ResponseWriter, r *http.Request) {
	if s.admin != nil {
		writeErr(w, http.StatusForbidden, errors.New("reveal in Finder is available only on the CyberData host"))
		return
	}
	id := r.PathValue("id")
	if err := s.svc.RevealInFinder(r.Context(), id); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "revealed"})
}

func (s *Server) handleListFolders(w http.ResponseWriter, r *http.Request) {
	res, err := s.svc.ListFolderDetails(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"folders": res})
}

func (s *Server) handleBrowseFS(w http.ResponseWriter, r *http.Request) {
	dir := r.URL.Query().Get("path")
	res, err := s.svc.BrowseDirectory(r.Context(), dir)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error":      err.Error(),
				"error_code": "root_permission_denied",
			})
			return
		}
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleReconnectFolder(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := s.svc.ReconnectFolder(r.Context(), id, "dashboard")
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeErr(w, http.StatusNotFound, err)
		case errors.Is(err, fs.ErrPermission):
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error":      "Permission denied for this folder. Allow CyberData access in your system privacy settings and try again.",
				"error_code": "root_permission_denied",
			})
		default:
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error":      err.Error(),
				"error_code": "root_unreadable",
			})
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "reconnected"})
}

func (s *Server) handleOpenPrivacySettings(w http.ResponseWriter, r *http.Request) {
	if s.admin != nil {
		writeErr(w, http.StatusForbidden, errors.New("privacy settings are available only on the CyberData host"))
		return
	}
	if err := s.svc.OpenPrivacySettings(r.Context()); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "opened"})
}

func (s *Server) handleAddFolder(w http.ResponseWriter, r *http.Request) {
	var req service.AddFolderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	root, err := s.svc.AddFolder(r.Context(), req, "dashboard")
	if errors.Is(err, store.ErrRevisionConflict) {
		writeErr(w, http.StatusConflict, errors.New("settings changed. Review folder access and try again"))
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, root)
}

func (s *Server) handleRemoveFolder(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.svc.RemoveFolder(r.Context(), id, "dashboard"); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "removing"})
}

func (s *Server) handleScanFolder(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	settings, err := s.svc.Store.GetSettings(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if settings.IndexingPaused {
		writeErr(w, http.StatusConflict, errors.New("resume indexing before starting a scan"))
		return
	}
	if id != "" {
		root, err := s.svc.Store.GetRoot(r.Context(), id)
		if err != nil || !root.Enabled || root.RemovalPending {
			writeErr(w, http.StatusNotFound, store.ErrNotFound)
			return
		}
	} else if roots, err := s.svc.Store.ListRoots(r.Context(), false); err != nil || len(roots) == 0 {
		writeErr(w, http.StatusConflict, errors.New("add a folder before starting a scan"))
		return
	}
	s.svc.Engine.TriggerScan(id)
	writeJSON(w, http.StatusOK, map[string]string{"status": "scan_triggered"})
}

func (s *Server) handleStopScan(w http.ResponseWriter, r *http.Request) {
	if !s.svc.Engine.StopScan(r.PathValue("id")) {
		writeErr(w, http.StatusConflict, errors.New("this scan is no longer running"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "stopping"})
}

func (s *Server) handleFolderPermission(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		AllowContent bool  `json:"allow_content"`
		ProfileID    int64 `json:"profile_rowid"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.svc.SetFolderContentPermission(r.Context(), id, req.ProfileID, req.AllowContent, "dashboard"); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"allow_content": req.AllowContent})
}

func (s *Server) handleFolderOverride(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		RelativeFolder string `json:"relative_folder"`
		NamesOnly      bool   `json:"names_only"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.svc.SetFolderNamesOnly(r.Context(), id, req.RelativeFolder, req.NamesOnly, "dashboard"); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"names_only": req.NamesOnly})
}

func (s *Server) handleAddExclusion(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		RelativePath string `json:"relative_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	ex, err := s.svc.AddSubfolderExclusion(r.Context(), id, req.RelativePath, "dashboard")
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, ex)
}

func (s *Server) handleRemoveExclusion(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.svc.RemoveSubfolderExclusion(r.Context(), id, "dashboard"); err != nil {
		if errors.Is(err, store.ErrCleanupPending) {
			writeErr(w, http.StatusConflict, err)
			return
		}
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
}

func (s *Server) handlePauseIndexing(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paused  *bool `json:"paused"`
		Minutes int   `json:"minutes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Paused == nil ||
		req.Minutes < 0 || req.Minutes > 1440 || (!*req.Paused && req.Minutes != 0) {
		writeErr(w, http.StatusBadRequest, errors.New("choose pause or resume and an optional pause of up to 24 hours"))
		return
	}
	if err := s.svc.Engine.SetPaused(r.Context(), *req.Paused, time.Duration(req.Minutes)*time.Minute); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"paused": *req.Paused})
}

func (s *Server) handleRetryDead(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	n, err := s.svc.Store.RetryFailures(r.Context(), q.Get("root_id"), q.Get("error_code"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.svc.Engine.WakeWorkers()
	writeJSON(w, http.StatusOK, map[string]int64{"requeued": n})
}

func (s *Server) handleUpdateSchedule(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DailyAt  string `json:"daily_at"`
		Timezone string `json:"timezone"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.svc.Store.SetSchedule(r.Context(), req.DailyAt, req.Timezone, "dashboard"); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"daily_at": req.DailyAt, "timezone": req.Timezone})
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	evs, err := s.svc.Store.ListAuditEvents(r.Context(), 50)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if evs == nil {
		evs = []store.AuditEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": evs})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}
