// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package web

import (
	"errors"
	"net/http"
	"strconv"
)

func (s *Server) registerProcessingRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/processing", func(w http.ResponseWriter, r *http.Request) {
		counts, err := s.svc.Store.Processing(r.Context())
		if err != nil {
			writeErr(w, 500, errors.New("cannot read processing totals"))
			return
		}
		writeJSON(w, 200, counts)
	})
	mux.HandleFunc("GET /api/processing/skips", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		offset, limit := 0, 25
		for name, dst := range map[string]*int{"offset": &offset, "limit": &limit} {
			if q.Has(name) {
				v, err := strconv.Atoi(q.Get(name))
				if err != nil || v < 0 || (name == "limit" && (v < 1 || v > 100)) {
					writeErr(w, 400, errors.New("invalid page"))
					return
				}
				*dst = v
			}
		}
		items, total, err := s.svc.Store.ProcessingSkips(r.Context(), limit, offset)
		if err != nil {
			writeErr(w, 500, errors.New("cannot read skipped files"))
			return
		}
		writeJSON(w, 200, map[string]any{"items": items, "total": total})
	})
}
