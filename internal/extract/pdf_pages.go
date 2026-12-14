// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"errors"
	"fmt"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
	"strings"
)

var ErrUnreadablePDF = errors.New("the PDF reader could not extract these pages")

type PDFPage struct {
	Number    int
	Text      string
	Method    string
	Truncated bool
	Image     []byte
}

type PDFDocument struct {
	Total int
	Pages []PDFPage
}

// Sample keeps each page's provenance and byte offsets in the retained
// sample. Model output cannot introduce page boundaries by imitating labels.
func (r *PDFDocument) Sample(b Budget) (*Result, error) {
	sample := &Result{Method: "pdf_text_v2", MimeType: "application/pdf", Truncated: len(r.Pages) < r.Total}
	var buf strings.Builder
	var text, vlm, failed int
	var title string
	var needsVision bool
	budget := b.MaxTextTokens
	if budget <= 0 {
		budget = DefaultMaxTextTokens
	}
	for i, p := range r.Pages {
		if p.Method == "failed" {
			failed++
			sample.Truncated = true
			continue
		}
		if p.Method == "scan" {
			needsVision = true
		}
		content := strings.TrimSpace(p.Text)
		if content == "" {
			continue
		}
		label := fmt.Sprintf("[Page %d]\n", p.Number)
		if p.Method == "vlm" {
			label = fmt.Sprintf("[Page %d · VLM transcription]\n", p.Number)
		}
		if buf.Len() > 0 {
			label = "\n\n" + label
		}
		remaining := budget*4 - buf.Len()
		if remaining <= len(label)+4 {
			sample.Truncated = true
			break
		}
		size := max(1, (remaining-len(label))/(4*(len(r.Pages)-i)))
		piece, _, truncated := trimToTokenBudget(content, size, p.Truncated)
		sample.Truncated = sample.Truncated || truncated
		if piece == "" {
			continue
		}
		buf.WriteString(label)
		start := buf.Len()
		buf.WriteString(piece)
		span := store.SampleRange{Kind: "pages", Start: p.Number, End: p.Number, Total: r.Total}
		if p.Method == "vlm" {
			vlm++
			span.TranscriptStart = start
			span.TranscriptEnd = buf.Len()
		} else {
			text++
			if title == "" {
				title = firstShortLine(piece)
			}
		}
		sample.Ranges = append(sample.Ranges, span)
	}
	if failed > 0 && buf.Len() == 0 && !needsVision {
		return nil, ErrUnreadablePDF
	}
	if vlm > 0 {
		sample.Method = "pdf_vlm"
		if text > 0 {
			sample.Method = "pdf_vlm_mixed"
		}
	}
	sample.Text = buf.String()
	sample.Tokens = estimateTokens(sample.Text)
	sample.TokenEstimated = sample.Text != ""
	sample.Facts = map[string]any{"page_count": r.Total, "text_pages": text, "vlm_pages": vlm}
	if needsVision {
		sample.Facts["needs_vision"] = true
	}
	if title != "" {
		sample.Facts["title"] = title
	}
	sample.UpdateHash()
	return sample, nil
}

func IndexedTranscripts(sa *store.SampleRecord) map[int]string {
	if sa == nil || sa.SampleText == "" || (sa.Method != "pdf_vlm" && sa.Method != "pdf_vlm_mixed") {
		return nil
	}
	pages := make(map[int]string)
	for _, span := range sa.Ranges {
		a, b := span.TranscriptStart, span.TranscriptEnd
		if span.Kind == "pages" && span.Start == span.End && span.Start > 0 && a > 0 && a < b && b <= len(sa.SampleText) {
			pages[span.Start] = sa.SampleText[a:b]
		}
	}
	return pages
}

func (r *PDFDocument) applyTranscripts(pages map[int]string) {
	for i, p := range r.Pages {
		if body := pages[p.Number]; p.Method == "scan" && body != "" {
			r.Pages[i].Text = body
			r.Pages[i].Method = "vlm"
		}
	}
}

func (r *PDFDocument) read(start, count int) *ReadOutput {
	out := &ReadOutput{Kind: "pages", Range: store.SampleRange{Kind: "pages", Start: start, End: start, Total: r.Total}}
	var parts []string
	for _, p := range r.Pages {
		text := strings.TrimSpace(p.Text)
		label := fmt.Sprintf("Page %d of %d", p.Number, r.Total)
		switch p.Method {
		case "vlm":
			label += " · Indexed VLM transcription (verify against original)"
		case "scan":
			if text == "" {
				text = "No indexed transcription. Open View page to analyze this scan."
			}
		case "failed":
			text = "This page could not be read."
		case "empty":
			text = "No readable text found on this page."
		}
		if p.Truncated {
			out.Warnings = append(out.Warnings, fmt.Sprintf("Page %d reached the text limit.", p.Number))
		}
		parts = append(parts, "--- "+label+" ---\n"+text)
		out.Range.End = p.Number
	}
	out.Content = strings.Join(parts, "\n\n")
	if len(parts) == 0 {
		out.Warnings = []string{fmt.Sprintf("This PDF has %d pages.", r.Total)}
	}
	if out.Range.End < r.Total {
		out.Truncated = true
		out.NextSelector = &Selector{Kind: "pages", Start: out.Range.End + 1, Count: count}
	}
	return out
}

func (r *PDFDocument) find(query string, limit int) []SearchMatch {
	var hits []SearchMatch
	lower := strings.ToLower(query)
	for _, page := range r.Pages {
		if !strings.Contains(strings.ToLower(page.Text), lower) {
			continue
		}
		locator := fmt.Sprintf("page %d of %d", page.Number, r.Total)
		if page.Method == "vlm" {
			locator += " · Indexed VLM transcription"
		}
		hits = append(hits, SearchMatch{Locator: locator, Snippet: makeSnippet(page.Text, query), Selector: Selector{Kind: "pages", Start: page.Number, Count: 1}})
		if len(hits) >= limit {
			break
		}
	}
	return hits
}
