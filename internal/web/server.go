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
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/RamboRogers/cyberdata/internal/mcpserver"
	"github.com/RamboRogers/cyberdata/internal/service"
	"github.com/RamboRogers/cyberdata/internal/store"
)

//go:embed assets
var assetsFS embed.FS

type Server struct {
	svc        *service.Service
	csrfToken  string
	sessionVal string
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

	// Opt-in authenticated Streamable HTTP MCP endpoint
	mux.Handle("/mcp", mcpserver.NewHTTPHandler(s.svc))

	// Bootstrap session / CSRF token for loopback dashboard operator
	mux.HandleFunc("GET /api/session", s.handleSession)

	// Read-only API routes
	mux.HandleFunc("GET /api/status", s.handleStatus)
	mux.HandleFunc("POST /api/search", s.handleSearch)
	mux.HandleFunc("GET /api/files/{id}", s.handleInspectFile)
	mux.HandleFunc("POST /api/files/{id}/read", s.handleReadFile)
	mux.HandleFunc("POST /api/files/{id}/find", s.handleFindInFile)
	mux.HandleFunc("GET /api/folders", s.handleListFolders)
	mux.HandleFunc("GET /api/fs/browse", s.handleBrowseFS)
	mux.HandleFunc("GET /api/models", s.handleGetModels)
	mux.HandleFunc("GET /api/audit", s.handleAudit)

	// State-changing operator routes (protected by session cookie + CSRF header)
	mux.Handle("POST /api/folders", s.requireOperator(http.HandlerFunc(s.handleAddFolder)))
	mux.Handle("DELETE /api/folders/{id}", s.requireOperator(http.HandlerFunc(s.handleRemoveFolder)))
	mux.Handle("POST /api/folders/{id}/scan", s.requireOperator(http.HandlerFunc(s.handleScanFolder)))
	mux.Handle("PUT /api/folders/{id}/check-profile", s.requireOperator(http.HandlerFunc(s.handleCheckProfile)))
	mux.Handle("POST /api/folders/{id}/permission", s.requireOperator(http.HandlerFunc(s.handleFolderPermission)))
	mux.Handle("POST /api/folders/{id}/override", s.requireOperator(http.HandlerFunc(s.handleFolderOverride)))
	mux.Handle("POST /api/folders/{id}/exclusions", s.requireOperator(http.HandlerFunc(s.handleAddExclusion)))
	mux.Handle("DELETE /api/exclusions/{id}", s.requireOperator(http.HandlerFunc(s.handleRemoveExclusion)))

	mux.Handle("POST /api/files/{id}/enrich", s.requireOperator(http.HandlerFunc(s.handleEnrichFile)))
	mux.Handle("POST /api/files/{id}/reveal", s.requireOperator(http.HandlerFunc(s.handleRevealFile)))

	mux.Handle("POST /api/models", s.requireOperator(http.HandlerFunc(s.handleUpsertModel)))
	mux.Handle("POST /api/models/{id}/test", s.requireOperator(http.HandlerFunc(s.handleTestModel)))
	mux.Handle("POST /api/models/{id}/activate", s.requireOperator(http.HandlerFunc(s.handleActivateModel)))

	mux.Handle("POST /api/indexing/pause", s.requireOperator(http.HandlerFunc(s.handlePauseIndexing)))
	mux.Handle("POST /api/indexing/retry-dead", s.requireOperator(http.HandlerFunc(s.handleRetryDead)))
	mux.Handle("POST /api/settings/schedule", s.requireOperator(http.HandlerFunc(s.handleUpdateSchedule)))

	mux.Handle("POST /api/indexing/scan", s.requireOperator(http.HandlerFunc(s.handleScanFolder)))
	mux.Handle("POST /api/folders/{id}/stop", s.requireOperator(http.HandlerFunc(s.handleStopScan)))
	s.registerScheduleRoutes(mux)
	s.registerAgentRoutes(mux)
	s.registerActivityRoutes(mux)
	s.registerPDFRoutes(mux)
	s.registerProcessingRoutes(mux)

	// Embedded dashboard static assets
	subFS, _ := fs.Sub(assetsFS, "assets")
	fileServer := http.FileServer(http.FS(subFS))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			s.setSessionCookie(w)
			data, err := assetsFS.ReadFile("assets/index.html")
			if err != nil {
				http.Error(w, "dashboard unavailable", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write(data)
			return
		}
		fileServer.ServeHTTP(w, r)
	})

	return s.securityHeaders(mux)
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
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireOperator(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	writeJSON(w, http.StatusOK, st)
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
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAddFolder(w http.ResponseWriter, r *http.Request) {
	var req service.AddFolderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	root, err := s.svc.AddFolder(r.Context(), req, "dashboard")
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

func (s *Server) handleGetModels(w http.ResponseWriter, r *http.Request) {
	res, err := s.svc.GetModelConfig(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleUpsertModel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Role       string   `json:"role"`
		ProfileID  string   `json:"profile_id"`
		Adapter    string   `json:"adapter"`
		Endpoint   string   `json:"endpoint"`
		ModelID    string   `json:"model_id"`
		Modalities []string `json:"modalities"`
		Activate   bool     `json:"activate"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	req.ProfileID, req.ModelID, req.Endpoint = strings.TrimSpace(req.ProfileID), strings.TrimSpace(req.ModelID), strings.TrimSpace(req.Endpoint)
	endpoint, err := url.Parse(req.Endpoint)
	if req.ProfileID == "" || req.ModelID == "" || err != nil || endpoint.Hostname() == "" || endpoint.User != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		writeErr(w, http.StatusBadRequest, errors.New("enter profile and model IDs and an HTTP or HTTPS endpoint without credentials, queries or fragments"))
		return
	}
	if !(req.Role == "summarizer" && req.Adapter == "openai_chat" || req.Role == "embeddings" && (req.Adapter == "openai_embeddings" || req.Adapter == "nemotron_v2")) {
		writeErr(w, http.StatusBadRequest, errors.New("adapter does not match model role"))
		return
	}
	opts := map[string]any{}
	if len(req.Modalities) > 0 {
		opts["modalities"] = req.Modalities
	}
	saved, err := s.svc.Store.UpsertModelProfile(r.Context(), store.ModelProfile{
		Role:      req.Role,
		ProfileID: req.ProfileID,
		Adapter:   req.Adapter,
		Endpoint:  req.Endpoint,
		ModelID:   req.ModelID,
		Options:   opts,
		Approved:  true,
	}, "dashboard")
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.Activate {
		if _, err := s.svc.SetActiveModelProfile(r.Context(), 0, saved.Role, saved.ProfileRowID, "dashboard"); err != nil {
			writeErr(w, http.StatusConflict, errors.New("profile saved but could not be activated"))
			return
		}
	}
	writeJSON(w, http.StatusCreated, saved)
}

func (s *Server) handleTestModel(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("invalid profile id"))
		return
	}
	res, err := s.svc.TestModelProfile(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleActivateModel(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("invalid profile id"))
		return
	}
	prof, err := s.svc.Store.GetModelProfile(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	rev, err := s.svc.SetActiveModelProfile(r.Context(), 0, prof.Role, id, "dashboard")
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"config_revision": rev})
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
