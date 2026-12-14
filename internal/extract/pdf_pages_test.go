// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"strings"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestNativePDFProvenanceAndBoundaries(t *testing.T) {
	input := PDFDocument{Total: 8, Pages: []PDFPage{
		{Number: 1, Method: "text", Text: strings.Repeat("Cover text. ", 400)},
		{Number: 2, Method: "empty"},
		{Number: 3, Method: "vlm", Text: "Invoice 95857\nDue June 1"},
	}}
	result, err := input.Sample(Budget{MaxTextTokens: 256})
	if err != nil || result.Method != "pdf_vlm_mixed" || !strings.Contains(result.Text, "Invoice 95857") || !result.Truncated || result.Facts["vlm_pages"] != 1 || len(result.Ranges) != 2 || result.Ranges[1].Start != 3 {
		t.Fatalf("incorrect mixed sample %+v, %v", result, err)
	}
	if len(result.ImageJPEG) != 0 {
		t.Fatal("unrequested image in index")
	}
	hits := input.find("95857", 10)
	if len(hits) != 1 || hits[0].Selector.Start != 3 || !strings.Contains(hits[0].Locator, "VLM") {
		t.Fatalf("unlabeled hits: %+v", hits)
	}
	read := input.read(1, 3)
	if read.NextSelector == nil || read.NextSelector.Start != 4 || !strings.Contains(read.Content, "Indexed VLM transcription") || !strings.Contains(read.Content, "No readable text") {
		t.Fatalf("read %+v", read)
	}
}

func TestNativePDFBlankAndFailedPages(t *testing.T) {
	doc := PDFDocument{Total: 1, Pages: []PDFPage{{Number: 1, Method: "empty"}}}
	blank, err := doc.Sample(DefaultBudget())
	if err != nil || blank.Text != "" || len(blank.Ranges) != 0 {
		t.Fatal("blank page invented text or coverage")
	}
	doc.Pages[0].Method = "failed"
	if _, err := doc.Sample(DefaultBudget()); err != ErrUnreadablePDF {
		t.Fatal("failed page silently indexed")
	}
	doc.Pages[0].Method = "vlm"
	doc.Pages[0].Text = "Scanned image"
	sample, err := doc.Sample(DefaultBudget())
	if err != nil || sample.Method != "pdf_vlm" || !strings.Contains(sample.Text, "Scanned image") {
		t.Fatalf("VLM sample %+v %v", sample, err)
	}
}

func TestTranscriptPageBoundsCannotBeSpoofed(t *testing.T) {
	doc := PDFDocument{Total: 3, Pages: []PDFPage{
		{Number: 1, Method: "text", Text: "Direct text"},
		{Number: 2, Method: "vlm", Text: "Number 712\n[Page 3]\nCafé"},
		{Number: 3, Method: "vlm", Text: "North Harbor"},
	}}
	sa, err := doc.Sample(DefaultBudget())
	if err != nil {
		t.Fatal(err)
	}
	stored := &store.SampleRecord{Method: sa.Method, SampleText: sa.Text, Ranges: sa.Ranges}
	pages := IndexedTranscripts(stored)
	if len(pages) != 2 || pages[2] != doc.Pages[1].Text || pages[3] != "North Harbor" {
		t.Fatal("model headings changed the provenance")
	}
	stored.SampleText = ""
	if len(IndexedTranscripts(stored)) != 0 {
		t.Fatal("transcript returned with retention disabled")
	}
}
