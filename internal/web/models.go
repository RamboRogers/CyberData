// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func (s *Server) registerModelRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/models", s.handleGetModels)
	mux.Handle("POST /api/models", s.requireOperator(http.HandlerFunc(s.handleAddModel)))
	mux.Handle("POST /api/models/discover", s.requireOperator(http.HandlerFunc(s.handleDiscoverModels)))
	mux.Handle("POST /api/models/test", s.requireOperator(http.HandlerFunc(s.handleTestDraft)))
	mux.Handle("POST /api/models/{id}/test", s.requireOperator(http.HandlerFunc(s.handleTestModel)))
	mux.Handle("POST /api/models/{id}/activate", s.requireOperator(http.HandlerFunc(s.handleActivateModel)))
	mux.Handle("PUT /api/models/{id}/credentials", s.requireOperator(http.HandlerFunc(s.handleModelCredentials)))
	mux.Handle("PUT /api/models/{id}/limits", s.requireOperator(http.HandlerFunc(s.handleModelLimits)))
	mux.Handle("PUT /api/models/chain", s.requireOperator(http.HandlerFunc(s.handleModelChain)))
	mux.Handle("DELETE /api/models/{id}", s.requireOperator(http.HandlerFunc(s.handleDeleteModel)))
}

func (s *Server) handleGetModels(w http.ResponseWriter, r *http.Request) {
	res, err := s.svc.GetModelConfig(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		*service.ModelConfigView
		Diagnostics []models.Diagnostic `json:"model_diagnostics"`
	}{res, s.svc.Models.Diagnostics()})
}

func modelError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, errors.New("model no longer available. Reload Models & System"))
	case errors.Is(err, store.ErrRevisionConflict):
		writeErr(w, http.StatusConflict, errors.New("settings changed. Reload Models & System and try again"))
	default:
		writeErr(w, http.StatusBadRequest, err)
	}
}

func decodeModelData(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		writeErr(w, http.StatusBadRequest, errors.New("invalid model settings"))
		return false
	}
	return true
}

type modelDraft struct {
	Role               string         `json:"role"`
	ProfileID          string         `json:"profile_id"`
	Adapter            string         `json:"adapter"`
	Endpoint           string         `json:"endpoint"`
	ModelID            string         `json:"model_id"`
	Modalities         []string       `json:"modalities"`
	APIKey             string         `json:"api_key"`
	APIKeyProfileRowID int64          `json:"api_key_profile_rowid"`
	APIKeyEnv          string         `json:"api_key_env"`
	Limits             map[string]any `json:"limits"`
	Placement          string         `json:"placement"`
	Activate           bool           `json:"activate"` // Older dashboards only specify activate.
	ConfigRevision     int64          `json:"config_revision"`
}

// A dashboard request must never be able to send arbitrary service environment
// variables to an endpoint. Existing operator-managed YAML profiles are separate.
var modelKeyName = regexp.MustCompile(`^CYBERDATA_MODEL_[A-Z0-9_]+$`)

func (s *Server) readModelDraft(w http.ResponseWriter, r *http.Request, requireID bool) *modelDraft {
	// Omitted limits are valid. An explicit null is not a limits object.
	d := modelDraft{Limits: map[string]any{}}
	if !decodeModelData(w, r, &d) {
		return nil
	}
	d.ModelID = strings.TrimSpace(d.ModelID)
	d.ProfileID = strings.TrimSpace(d.ProfileID)
	d.APIKeyEnv = strings.TrimSpace(d.APIKeyEnv)
	if d.ProfileID == "" {
		d.ProfileID = d.ModelID
	}
	if requireID && d.ModelID == "" {
		writeErr(w, http.StatusBadRequest, errors.New("enter a model ID from your server"))
		return nil
	}
	if !d.validateCredentials(w, r) {
		return nil
	}
	for _, modality := range d.Modalities {
		if d.Role != "summarizer" || (modality != "text" && modality != "image") {
			writeErr(w, http.StatusBadRequest, errors.New("only summarizers support text and image options"))
			return nil
		}
	}
	endpoint, err := models.Endpoint(d.Role, d.Adapter, d.Endpoint)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return nil
	}
	d.Endpoint = endpoint
	// Copy settings by reference so a saved secret never enters the browser.
	if d.APIKeyProfileRowID != 0 {
		src, err := s.svc.Store.GetModelProfile(r.Context(), d.APIKeyProfileRowID)
		if err != nil {
			modelError(w, err)
			return nil
		}
		key, _ := src.Options["api_key"].(string)
		if src.Role != d.Role || src.Adapter != d.Adapter || src.Endpoint != endpoint || key == "" {
			writeErr(w, http.StatusBadRequest, errors.New("enter a new API key for this connection"))
			return nil
		}
		d.APIKey = key
	}
	if err := store.ValidateModelLimits(d.Role, d.Limits); err != nil {
		modelError(w, err)
		return nil
	}
	return &d
}

func (d *modelDraft) validateCredentials(w http.ResponseWriter, r *http.Request) bool {
	if d.APIKeyEnv != "" || d.APIKey != "" || d.APIKeyProfileRowID != 0 {
		if _, remote := remoteSession(r); !remote && !localDashboard(r) {
			writeErr(w, http.StatusForbidden, errors.New("use the local dashboard or sign in as an administrator to configure a model API key"))
			return false
		}
		if d.APIKeyEnv != "" && (d.APIKey != "" || d.APIKeyProfileRowID != 0) ||
			d.APIKey != "" && d.APIKeyProfileRowID != 0 {
			writeErr(w, http.StatusBadRequest, errors.New("choose only one API key source"))
			return false
		}
		if d.APIKey != "" && !config.ValidModelAPIKey(d.APIKey) {
			writeErr(w, http.StatusBadRequest, errors.New("enter a valid API key without spaces or line breaks"))
			return false
		}
		if d.APIKeyEnv != "" && !modelKeyName.MatchString(d.APIKeyEnv) {
			writeErr(w, http.StatusBadRequest, errors.New("enter an environment variable name such as CYBERDATA_MODEL_KEY"))
			return false
		}
	}
	return true
}

func (s *Server) handleModelCredentials(w http.ResponseWriter, r *http.Request) {
	id := modelRowID(w, r)
	if id == 0 {
		return
	}
	var req struct {
		ConfigRevision int64  `json:"config_revision"`
		APIKey         string `json:"api_key"`
		APIKeyEnv      string `json:"api_key_env"`
		Clear          bool   `json:"clear"`
	}
	if !decodeModelData(w, r, &req) {
		return
	}
	d := modelDraft{APIKey: req.APIKey, APIKeyEnv: strings.TrimSpace(req.APIKeyEnv)}
	if req.Clear == (d.APIKey != "" || d.APIKeyEnv != "") {
		writeErr(w, http.StatusBadRequest, errors.New("provide a key, an environment variable or an explicit request to remove credentials"))
		return
	}
	if !d.validateCredentials(w, r) {
		return
	}
	rev, err := s.svc.Store.SetModelCredentials(r.Context(), req.ConfigRevision, id, d.APIKey, d.APIKeyEnv, "dashboard")
	if err != nil {
		modelError(w, err)
		return
	}
	s.svc.Engine.WakeWorkers()
	writeJSON(w, http.StatusOK, map[string]int64{"config_revision": rev})
}

func (d *modelDraft) profile() store.ModelProfile {
	opts := map[string]any{}
	if len(d.Modalities) > 0 {
		opts["modalities"] = d.Modalities
	}
	if d.APIKey != "" {
		opts["api_key"] = d.APIKey
	}
	if d.APIKeyEnv != "" {
		opts["api_key_env"] = d.APIKeyEnv
	}
	if len(d.Limits) > 0 {
		opts["limits"] = d.Limits
	}
	return store.ModelProfile{
		Role: d.Role, ProfileID: d.ProfileID, Adapter: d.Adapter, Endpoint: d.Endpoint,
		ModelID: d.ModelID, Options: opts, Approved: true,
	}
}

func (s *Server) handleDiscoverModels(w http.ResponseWriter, r *http.Request) {
	d := s.readModelDraft(w, r, false)
	if d == nil {
		return
	}
	ids, err := s.svc.Models.Discover(r.Context(), d.profile())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string][]string{"model_ids": ids})
}

func (s *Server) handleTestDraft(w http.ResponseWriter, r *http.Request) {
	d := s.readModelDraft(w, r, true)
	if d == nil {
		return
	}
	// Share the endpoint's concurrency budget with indexing and interactive work.
	writeJSON(w, http.StatusOK, s.svc.Models.TestProfile(r.Context(), d.profile()))
}

func (s *Server) handleAddModel(w http.ResponseWriter, r *http.Request) {
	d := s.readModelDraft(w, r, true)
	if d == nil {
		return
	}
	if d.Placement == "" {
		d.Placement = "saved"
		if d.Activate {
			d.Placement = "primary"
		}
	}
	if d.ConfigRevision < 0 || d.Activate && d.Placement != "primary" {
		writeErr(w, http.StatusBadRequest, errors.New("invalid model settings"))
		return
	}
	saved, err := s.svc.AddModelProfile(r.Context(), d.ConfigRevision, d.profile(), d.Placement, "dashboard")
	if err != nil {
		modelError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

func modelRowID(w http.ResponseWriter, r *http.Request) int64 {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, errors.New("invalid model profile ID"))
		return 0
	}
	return id
}

func (s *Server) handleTestModel(w http.ResponseWriter, r *http.Request) {
	id := modelRowID(w, r)
	if id == 0 {
		return
	}
	res, err := s.svc.TestModelProfile(r.Context(), id)
	if err != nil {
		modelError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleActivateModel(w http.ResponseWriter, r *http.Request) {
	id := modelRowID(w, r)
	if id == 0 {
		return
	}
	prof, err := s.svc.Store.GetModelProfile(r.Context(), id)
	if err != nil {
		modelError(w, err)
		return
	}
	rev, err := s.svc.SetActiveModelProfile(r.Context(), 0, prof.Role, id, "dashboard")
	if err != nil {
		modelError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"config_revision": rev})
}

func (s *Server) handleModelLimits(w http.ResponseWriter, r *http.Request) {
	id := modelRowID(w, r)
	if id == 0 {
		return
	}
	var req struct {
		ConfigRevision int64          `json:"config_revision"`
		Limits         map[string]any `json:"limits"`
	}
	if !decodeModelData(w, r, &req) {
		return
	}
	rev, err := s.svc.Store.SetModelLimits(r.Context(), req.ConfigRevision, id, req.Limits, "dashboard")
	if err != nil {
		modelError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"config_revision": rev})
}

func (s *Server) handleModelChain(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Role           string  `json:"role"`
		ProfileRowIDs  []int64 `json:"profile_rowids"`
		ConfigRevision int64   `json:"config_revision"`
	}
	if !decodeModelData(w, r, &req) {
		return
	}
	// An explicit empty list disables the role. Missing or null must not do that.
	if req.ProfileRowIDs == nil || req.ConfigRevision < 0 {
		writeErr(w, http.StatusBadRequest, errors.New("provide an ordered list of model IDs"))
		return
	}
	rev, err := s.svc.SetModelChain(r.Context(), req.ConfigRevision, req.Role, req.ProfileRowIDs, "dashboard")
	if err != nil {
		modelError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"config_revision": rev})
}

func (s *Server) handleDeleteModel(w http.ResponseWriter, r *http.Request) {
	id := modelRowID(w, r)
	if id == 0 {
		return
	}
	var expected int64
	if r.URL.RawQuery != "" {
		q, queryErr := url.ParseQuery(r.URL.RawQuery)
		rev, err := strconv.ParseInt(q.Get("config_revision"), 10, 64)
		if queryErr != nil || len(q) != 1 || len(q["config_revision"]) != 1 || err != nil || rev <= 0 {
			writeErr(w, http.StatusBadRequest, errors.New("invalid configuration revision"))
			return
		}
		expected = rev
	}
	rev, err := s.svc.DeleteModelProfile(r.Context(), expected, id, "dashboard")
	if err != nil {
		modelError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"config_revision": rev})
}
