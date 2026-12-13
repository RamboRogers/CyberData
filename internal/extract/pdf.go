// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"strings"
)

func samplePDF(mr *MeteredReaderAt, b Budget) (*Result, error) {
	maxPages := b.MaxPDFPages
	if maxPages <= 0 {
		maxPages = DefaultMaxPDFPages
	}
	render := 0
	if b.RenderPDFScans {
		render = min(maxPages, 3)
	}
	doc, err := pdfPages(mr, 1, min(maxPages, 150), render, 0)
	if err != nil {
		return nil, err
	}
	result, err := doc.Sample(b)
	if err == nil && b.RenderPDFScans && result.Facts["needs_vision"] == true {
		result.PDF = doc
	}
	return result, err
}

func readPDFPages(mr *MeteredReaderAt, start, count int, pages map[int]string) (*ReadOutput, error) {
	doc, err := pdfPages(mr, start, count, 0, 0)
	if err != nil {
		return nil, err
	}
	doc.applyTranscripts(pages)
	return doc.read(start, count), nil
}

func findInPDF(mr *MeteredReaderAt, query string, maxHits int, pages map[int]string) ([]SearchMatch, error) {
	doc, err := pdfPages(mr, 1, 150, 0, 0)
	if err != nil {
		return nil, err
	}
	doc.applyTranscripts(pages)
	return doc.find(query, maxHits), nil
}

func normalizePDFText(s string) string {
	lines := strings.Split(s, "\n")
	var out []string
	for _, ln := range lines {
		t := strings.Join(strings.Fields(ln), " ")
		if t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, "\n")
}

func firstShortLine(s string) string {
	for _, ln := range strings.Split(s, "\n") {
		t := strings.TrimSpace(ln)
		if len(t) >= 4 && len(t) <= 140 {
			return t
		}
	}
	return ""
}
