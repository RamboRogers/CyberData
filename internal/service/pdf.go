// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/RamboRogers/cyberdata/internal/extract"
	"github.com/RamboRogers/cyberdata/internal/models"
	"github.com/RamboRogers/cyberdata/internal/store"
)

type PDFPageRequest struct {
	FileRevision int64 `json:"file_revision"`
	Page         int   `json:"page"`
	ProfileID    int64 `json:"profile_rowid,omitempty"`
}
type PDFPageResult struct {
	Analysis   *models.PDFInsights `json:"analysis,omitempty"`
	Page       int                 `json:"page"`
	Total      int                 `json:"total"`
	Image      []byte              `json:"image,omitempty"`
	Transcript string              `json:"transcript,omitempty"`
	Model      string              `json:"model,omitempty"`
}

var pdfTranscriptions = make(chan struct{}, 2)

// Pin explicit page requests to the revision and destination the operator
// saw. A local preview does not itself grant permission to call a model.
func (s *Service) pdfAccess(ctx context.Context, id string, req PDFPageRequest) (*store.FileRecord, *store.ModelProfile, error) {
	f, err := s.Store.GetFileByID(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if err = s.authorizeFileAccess(ctx, f, nil); err != nil {
		return nil, nil, err
	}
	if f.SizeBytes <= 0 || f.FileFamily != "pdf" || req.Page < 1 || req.Page > 1_000_000 {
		return nil, nil, extract.ErrInvalidSelector
	}
	if req.FileRevision != f.FileRevision {
		return nil, nil, fmt.Errorf("%w: reopen this PDF before continuing", store.ErrRevisionConflict)
	}
	if req.ProfileID == 0 {
		return f, nil, nil
	}
	pipeline, err := s.previewPipeline(ctx, f)
	if err != nil {
		return nil, nil, err
	}
	if pipeline != fmt.Sprintf("label_selected:p%d:manual", req.ProfileID) {
		return nil, nil, errors.New("check folder preview permission for this model and reopen the PDF")
	}
	p, err := s.Store.GetModelProfile(ctx, req.ProfileID)
	if err != nil || !p.Approved || !models.SupportsVision(*p) {
		return nil, nil, errors.New("choose an active summarizer with vision support")
	}
	return f, p, nil
}

func (s *Service) PDFPage(ctx context.Context, id string, req PDFPageRequest) (PDFPageResult, error) {
	var result PDFPageResult
	f, _, err := s.pdfAccess(ctx, id, req)
	if err != nil {
		return result, err
	}
	if req.ProfileID != 0 {
		select {
		case pdfTranscriptions <- struct{}{}:
			defer func() { <-pdfTranscriptions }()
		default:
			return result, errors.New("two pages are already being transcribed. Try again shortly")
		}
	}
	image, total, err := s.Engine.PDFPage(ctx, f, req.Page)
	if err != nil {
		return result, err
	}
	_, model, err := s.pdfAccess(ctx, id, req)
	if err != nil {
		return result, err
	}
	result.Page, result.Total = req.Page, total
	if model == nil {
		result.Image = image
		return result, nil
	}
	modelCtx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	analysis, err := s.Models.AnalyzePDF(modelCtx, *model, image)
	if err != nil {
		return PDFPageResult{}, err
	}
	if _, _, err = s.pdfAccess(ctx, id, req); err != nil {
		return PDFPageResult{}, err
	}
	analysis.Insights.Page = req.Page
	result.Analysis = &analysis.Insights
	result.Transcript, result.Model = analysis.Transcript, model.ModelID
	return result, nil
}
