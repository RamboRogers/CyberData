// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/extract"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/policy"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

// Local-only requests must never send a page, even if permissions
// change after they are queued.
func (e *Engine) pageProfiles(ctx context.Context, f *store.FileRecord, pipeline string) summaryRoute {
	if f.SizeBytes == 0 || !extract.PDFReaderAvailable() || pipeline == "portable-v1:local" || pipeline == "extract_titles:manual" {
		return summaryRoute{}
	}
	route, err := e.summarizers(ctx, f.RootID, true, true)
	key := fmt.Sprintf(":p%d", route.primary)
	if err != nil || !(route.accepts(pipeline) || pipeline == "pdf_vlm"+key || pipeline == "extract_titles"+key || pipeline == "extract_titles:pdf-refresh-v2") {
		return summaryRoute{}
	}
	return route
}

// Retry the entire document on the next vision model. Never mix partial
// transcripts from different providers under one producer's name.
func (e *Engine) analyzeScans(ctx context.Context, j store.IndexJob, f *store.FileRecord, root string, route summaryRoute, original *extract.Result, budget extract.Budget) (*extract.Result, *store.SummaryRecord, string, error) {
	if len(route.profiles) == 0 || original.PDF == nil {
		return nil, nil, "pdf_vlm_permission", nil
	}
	var result *extract.Result
	var summary *store.SummaryRecord
	var code string
	err := e.trySummarizers(ctx, route, j, true, func(attempt context.Context, p store.ModelProfile) error {
		var providerErr error
		result, summary, code, providerErr = e.analyzeDocument(attempt, j, f, root, route.primary, p, original, budget)
		return providerErr
	})
	if errors.Is(err, store.ErrRevisionConflict) {
		return nil, nil, "pdf_vlm_permission", nil
	}
	return result, summary, code, err
}

// Model work runs in the daemon. The renderer never sees profile settings,
// and no page images are sent to SQLite.
func (e *Engine) analyzeDocument(ctx context.Context, j store.IndexJob, f *store.FileRecord, root string, primary int64, profile store.ModelProfile, original *extract.Result, budget extract.Budget) (*extract.Result, *store.SummaryRecord, string, error) {
	doc := *original.PDF
	doc.Pages = slices.Clone(doc.Pages)
	var insights []models.PDFInsights
	var keywords, parts []string
	for i, p := range doc.Pages {
		if p.Method != "scan" || len(p.Image) == 0 {
			continue
		}
		// Check again after the endpoint queue and before any corrected
		// image is dispatched. A page never inherits another model's grant.
		pageCtx, cancel := context.WithTimeout(ctx, time.Duration(profile.Limits().PDFPageTimeoutSeconds)*time.Second)
		pageCtx = models.WithRequest(pageCtx, models.RequestInfo{
			Stage: "pdf", Page: p.Number, JobID: j.JobID, Attempt: j.Attempts,
			Authorize: func(check context.Context) error {
				if !e.currentSource(check, root, f) {
					return fmt.Errorf("%w: source changed", store.ErrRevisionConflict)
				}
				if !e.previewAllowed(check, f, primary, profile.ProfileRowID) {
					return store.ErrRevisionConflict
				}
				return nil
			},
		})
		answer, err := e.Models.AnalyzePDF(pageCtx, profile, p.Image)
		cancel()
		if err != nil {
			if errors.Is(err, store.ErrRevisionConflict) && !e.currentSource(ctx, root, f) {
				return nil, nil, "file_changed", nil
			}
			return nil, nil, "", err
		}
		page := &doc.Pages[i]
		page.Image = nil
		page.Method = "vlm"
		page.Text = answer.Transcript
		if strings.EqualFold(page.Text, "[no readable text]") || strings.EqualFold(page.Text, "[illegible]") {
			// Do not treat an unreadable page as a successful OCR replacement.
			if answer.Insights.Visuals == "" {
				return nil, nil, "pdf_vlm_empty", nil
			}
			page.Text = ""
		}
		info := answer.Insights
		info.Page = p.Number
		insights = append(insights, info)
		parts = append(parts, fmt.Sprintf("Page %d · %s", p.Number, info.Summary))
		keywords = append(keywords, info.DocumentType, info.Visuals)
		keywords = append(keywords, info.KeyFacts...)
	}
	if len(insights) == 0 {
		return nil, nil, "pdf_vlm_empty", nil
	}
	result, err := doc.Sample(budget)
	if err != nil || (result.Text == "" && strings.HasPrefix(j.PipelineKey, "pdf_vlm:")) {
		return nil, nil, "pdf_vlm_empty", nil
	}
	if !e.currentSource(ctx, root, f) {
		return nil, nil, "file_changed", nil
	}
	if !e.previewAllowed(ctx, f, primary, profile.ProfileRowID) {
		return nil, nil, "pdf_vlm_permission", nil
	}
	result.SourceBytesRead = original.SourceBytesRead
	result.Facts["vlm_model"] = profile.ModelID
	result.Facts["vlm_pages"] = len(insights)
	if result.Method == "pdf_text_v2" {
		if result.Text == "" {
			result.Method = "pdf_vlm"
		} else {
			result.Method = "pdf_vlm_mixed"
		}
		result.UpdateHash()
	}
	summary := store.SummaryRecord{
		FileRowID: f.FileRowID, FileRevision: f.FileRevision, ProfileRowID: profile.ProfileRowID,
		SummaryPromptVersion: "pdf-vision-v1", SummaryInputHash: store.HashString(fmt.Sprintf("%d|%s|pdf-vision-v1", profile.ProfileRowID, result.SampleHash)),
		ContentSummary: strings.Join(parts, "\n"), Generated: map[string]any{"pages": insights, "keywords": keywords},
	}
	return result, &summary, "", nil
}

func (e *Engine) currentSource(ctx context.Context, root string, f *store.FileRecord) bool {
	if ctx.Err() != nil {
		return false
	}
	fp, info, err := policy.SafeOpenFile(root, f.RelativePath)
	if err != nil {
		return false
	}
	defer fp.Close()
	if info.Size() == 0 {
		_ = e.Store.DeleteFileRevision(ctx, f.FileID, f.FileRevision)
		return false
	}
	return matchesSignature(fp, info, f.StatSignature)
}
