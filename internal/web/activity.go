// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func (s *Server) registerActivityRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/activity", s.handleActivity)
	mux.Handle("POST /api/indexing/jobs/{id}/retry", s.jobAction(s.svc.Store.RetryJob, "queued"))
	mux.Handle("POST /api/indexing/jobs/{id}/cancel", s.jobAction(s.svc.Store.CancelJob, "cancelled"))
}

func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := 50, 0
	for key, value := range map[string]*int{"limit": &limit, "offset": &offset} {
		if q.Has(key) {
			n, err := strconv.Atoi(q.Get(key))
			if err != nil {
				writeErr(w, http.StatusBadRequest, store.ErrInvalidActivityFilter)
				return
			}
			*value = n
		}
	}
	activity, err := s.svc.Store.GetActivity(r.Context(), q.Get("state"), q.Get("root_id"), q.Get("error_code"), limit, offset)
	if errors.Is(err, store.ErrInvalidActivityFilter) {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, activity)
}

func (s *Server) jobAction(update func(context.Context, int64) error, status string) http.Handler {
	return s.requireOperator(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			writeErr(w, http.StatusBadRequest, errors.New("invalid job id"))
			return
		}
		if err := update(r.Context(), id); err != nil {
			if errors.Is(err, store.ErrJobUnavailable) {
				writeErr(w, http.StatusConflict, err)
				return
			}
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		if status == "queued" {
			s.svc.Engine.WakeWorkers()
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": status})
	}))
}
