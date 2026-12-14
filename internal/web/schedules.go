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

func (s *Server) registerScheduleRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/schedules", s.listSchedules)
	mux.Handle("POST /api/schedules", s.requireOperator(http.HandlerFunc(s.saveSchedule)))
	mux.Handle("PUT /api/schedules/{id}", s.requireOperator(http.HandlerFunc(s.saveSchedule)))
	mux.Handle("DELETE /api/schedules/{id}", s.requireOperator(http.HandlerFunc(s.deleteSchedule)))
	mux.Handle("POST /api/schedules/{id}/run", s.requireOperator(http.HandlerFunc(s.runSchedule)))
}

func (s *Server) listSchedules(w http.ResponseWriter, r *http.Request) {
	list, err := s.svc.Store.ListSchedules(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"schedules": list})
}

func (s *Server) saveSchedule(w http.ResponseWriter, r *http.Request) {
	sc := store.Schedule{Enabled: true}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	dec.DisallowUnknownFields()
	if dec.Decode(&sc) != nil || dec.Decode(new(any)) != io.EOF {
		writeErr(w, http.StatusBadRequest, errors.New("invalid schedule data"))
		return
	}
	sc.ID = r.PathValue("id") // IDs and run times are always server-owned.
	saved, err := s.svc.Store.SaveSchedule(r.Context(), sc, "dashboard")
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	code := http.StatusOK
	if r.Method == http.MethodPost {
		code = http.StatusCreated
	}
	writeJSON(w, code, saved)
}

func (s *Server) deleteSchedule(w http.ResponseWriter, r *http.Request) {
	err := s.svc.Store.DeleteSchedule(r.Context(), r.PathValue("id"), "dashboard")
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
}

func (s *Server) runSchedule(w http.ResponseWriter, r *http.Request) {
	list, err := s.svc.Store.ListSchedules(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	for _, sc := range list {
		if sc.ID != r.PathValue("id") {
			continue
		}
		// Running once should honor the same pause and folder checks as a
		// manual rescan and leave the recurring schedule unchanged.
		r.SetPathValue("id", sc.RootID)
		s.handleScanFolder(w, r)
		return
	}
	writeErr(w, http.StatusNotFound, store.ErrNotFound)
}
