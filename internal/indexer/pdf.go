// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/RamboRogers/cyberdata/internal/extract"
	"github.com/RamboRogers/cyberdata/internal/models"
	"github.com/RamboRogers/cyberdata/internal/policy"
	"github.com/RamboRogers/cyberdata/internal/store"
)

// Pin the model at dispatch. Local-only manual requests must never send
// a page, even if permissions change after they are queued.
func (e *Engine) pageProfile(ctx context.Context, f *store.FileRecord, pipeline string) *store.ModelProfile {
	if f.SizeBytes == 0 || !extract.PDFReaderAvailable() {
		return nil
	}
	s, err := e.Store.GetSettings(ctx)
	if err != nil || s.SummarizerProfileRowID == nil {
		return nil
	}
	id := *s.SummarizerProfileRowID
	key := fmt.Sprintf(":p%d", id)
	switch pipeline {
	case "portable-v1" + key, "portable-v1" + key + ":label", "pdf_vlm" + key, "extract_titles" + key, "label_selected" + key, "label_selected" + key + ":manual", "extract_titles:pdf-refresh-v2":
	default:
		return nil
	}
	p, err := e.Store.GetModelProfile(ctx, id)
	if err != nil || !p.Approved || !models.SupportsVision(*p) || !e.isFilePermittedForModel(ctx, f, id, true) {
		return nil
	}
	return p
}

// Model work runs in the daemon. The renderer never sees profile settings,
// and no page images are sent to SQLite.
func (e *Engine) analyzeScans(ctx context.Context, j store.IndexJob, f *store.FileRecord, root string, profile *store.ModelProfile, original *extract.Result, budget extract.Budget) (*extract.Result, *store.SummaryRecord, string) {
	if profile == nil || original.PDF == nil {
		return nil, nil, "pdf_vlm_permission"
	}
	ctx, cancel := context.WithTimeout(ctx, 85*time.Second)
	defer cancel()
	var insights []models.PDFInsights
	var keywords, parts []string
	for i, p := range original.PDF.Pages {
		if p.Method != "scan" || len(p.Image) == 0 {
			continue
		}
		// Verify both the current grant and the actual file on disk before
		// each page, including later pages of a slow multi-page document.
		if !e.currentSource(ctx, root, f) {
			return nil, nil, "file_changed"
		}
		current := e.pageProfile(ctx, f, j.PipelineKey)
		if current == nil || current.ProfileRowID != profile.ProfileRowID {
			return nil, nil, "pdf_vlm_permission"
		}
		answer, err := e.Models.AnalyzePDF(ctx, *profile, p.Image)
		if err != nil {
			return nil, nil, "pdf_vlm_unavailable"
		}
		page := &original.PDF.Pages[i]
		page.Image = nil
		page.Method = "vlm"
		page.Text = answer.Transcript
		if strings.EqualFold(page.Text, "[no readable text]") || strings.EqualFold(page.Text, "[illegible]") {
			// Do not treat an unreadable page as a successful OCR replacement.
			if answer.Insights.Visuals == "" {
				return nil, nil, "pdf_vlm_empty"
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
		return nil, nil, "pdf_vlm_empty"
	}
	result, err := original.PDF.Sample(budget)
	if err != nil || (result.Text == "" && strings.HasPrefix(j.PipelineKey, "pdf_vlm:")) {
		return nil, nil, "pdf_vlm_empty"
	}
	if !e.currentSource(ctx, root, f) {
		return nil, nil, "file_changed"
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
	return result, &summary, ""
}

func (e *Engine) currentSource(ctx context.Context, root string, f *store.FileRecord) bool {
	if ctx.Err() != nil {
		return false
	}
	fp, info, err := policy.SafeOpenFile(root, f.RelativePath)
	if err != nil {
		return false
	}
	fp.Close()
	if info.Size() == 0 {
		_ = e.Store.DeleteFileRevision(ctx, f.FileID, f.FileRevision)
		return false
	}
	_, _, sig := fileStatMeta(info)
	return sig == f.StatSignature
}
