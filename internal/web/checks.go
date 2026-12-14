// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func (s *Server) handleCheckProfile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Profile string          `json:"profile"`
		Minutes json.RawMessage `json:"interval_minutes"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
		writeErr(w, http.StatusBadRequest, errors.New("invalid check profile data"))
		return
	}
	var minutes *int
	if req.Minutes != nil && (json.Unmarshal(req.Minutes, &minutes) != nil || minutes == nil) {
		writeErr(w, http.StatusBadRequest, errors.New("enter a whole number of minutes"))
		return
	}
	err := s.svc.Store.SetCheckProfile(r.Context(), r.PathValue("id"), req.Profile, minutes, "dashboard")
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}
