// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"errors"
	"github.com/RamboRogers/cyberdata/v2/internal/extract"
	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
	"io"
	"net/http"
)

// Model calls and recovery actions require an operator session. Read Source
// and MCP stay entirely local, even when a vision profile is configured.
func (s *Server) registerPDFRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/pdf/status", func(w http.ResponseWriter, r *http.Request) {
		stats, err := s.svc.Store.PDFStats(r.Context())
		if err != nil {
			writeErr(w, 500, errors.New("cannot check PDF coverage"))
			return
		}
		writeJSON(w, 200, stats)
	})
	mux.Handle("POST /api/pdf/refresh-vlm", s.requireOperator(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Profile int64 `json:"profile_rowid"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req) != nil || req.Profile <= 0 {
			writeErr(w, 400, errors.New("choose a vision profile"))
			return
		}
		if !extract.PDFReaderAvailable() {
			writeErr(w, 409, errors.New("install the PDF renderer first"))
			return
		}
		n, err := s.svc.Store.QueueVLMRefresh(r.Context(), req.Profile)
		if errors.Is(err, store.ErrRevisionConflict) {
			writeErr(w, 409, errors.New("model changed, review the current destination"))
			return
		}
		if err != nil {
			writeErr(w, 500, errors.New("could not queue vision analysis"))
			return
		}
		s.svc.Engine.WakeWorkers()
		writeJSON(w, 202, map[string]int64{"queued": n})
	})))
	mux.Handle("POST /api/pdf/repair", s.requireOperator(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !extract.PDFReaderAvailable() {
			writeErr(w, 409, errors.New("the PDF renderer is unavailable"))
			return
		}
		n, err := s.svc.Store.QueuePDFRepair(r.Context())
		if err != nil {
			writeErr(w, 500, errors.New("could not queue PDF repairs"))
			return
		}
		s.svc.Engine.WakeWorkers()
		writeJSON(w, 202, map[string]int64{"queued": n})
	})))
	mux.Handle("POST /api/files/{id}/pdf-page", s.requireOperator(http.HandlerFunc(s.handlePDFPage)))
}

func (s *Server) handlePDFPage(w http.ResponseWriter, r *http.Request) {
	var req service.PDFPageRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || req.FileRevision < 1 || req.Page < 1 || req.ProfileID < 0 {
		writeErr(w, 400, errors.New("select a valid PDF page and revision"))
		return
	}
	result, err := s.svc.PDFPage(r.Context(), r.PathValue("id"), req)
	if err != nil {
		code := http.StatusBadRequest
		switch {
		case errors.Is(err, store.ErrRevisionConflict):
			code = http.StatusConflict
		case errors.Is(err, store.ErrNotFound):
			code = http.StatusNotFound
		case errors.Is(err, extract.ErrBudgetExceeded):
			err = errors.New("PDF exceeds the 16 MiB page preview limit")
		case errors.Is(err, extract.ErrInvalidSelector):
			err = errors.New("choose a page within this PDF")
		case errors.Is(err, extract.ErrUnsupportedFile):
			err = errors.New("page preview is unavailable for this file")
		}
		writeErr(w, code, err)
		return
	}
	writeJSON(w, 200, result)
}
