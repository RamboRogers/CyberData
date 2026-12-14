// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/extract"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

// Like the daemon executable, the package test binary can run a one-shot
// extractor. Simulate a stuck open and an unrecoverable parser crash here
// without teaching production code about test fixtures.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "__sample" {
		data, _ := io.ReadAll(os.Stdin)
		var req sampleRequest
		if json.Unmarshal(data, &req) != nil {
			os.Exit(2)
		}
		switch req.RelativePath {
		case "hang.txt":
			time.Sleep(time.Minute)
		case "panic.txt":
			panic("test parser crash")
		}
		if RunSampleHelper(bytes.NewReader(data), os.Stdout) != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestHelperTimeoutAndCrash(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if r := sampleIsolated(ctx, sampleRequest{RelativePath: "hang.txt"}); r.Code != "extract_timeout" || time.Since(start) > 3*time.Second {
		t.Fatalf("stuck helper: %+v after %v", r, time.Since(start))
	}
	if r := sampleIsolated(t.Context(), sampleRequest{RelativePath: "panic.txt"}); r.Code != "extract_crash" {
		t.Fatalf("crashed helper: %+v", r)
	}
}

func TestSamplerRejectsChangedFile(t *testing.T) {
	e, dir := testEngine(t)
	addFile(t, e, dir, "changed.txt", "new contents")
	r := sampleIsolated(t.Context(), sampleRequest{Root: dir, RelativePath: "changed.txt", Signature: "old"})
	if r.Code != "file_changed" || r.Sample != nil {
		t.Fatalf("stale revision returned data: %+v", r)
	}
}

func TestInteractiveHelpersBoundFailures(t *testing.T) {
	e, dir := testEngine(t)
	get := func(name string) *store.FileRecord {
		t.Helper()
		ref := addFile(t, e, dir, name, "fixture")
		f, err := e.Store.GetFileByID(t.Context(), ref.FileID)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	stuck := get("hang.txt")
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if out, err := e.ReadSource(ctx, stuck, extract.Selector{}); !errors.Is(err, context.DeadlineExceeded) || out != nil || time.Since(start) > 3*time.Second {
		t.Fatalf("stuck read = %+v, err = %v", out, err)
	}
	if matches, err := e.FindSource(t.Context(), get("panic.txt"), "fixture", 1); err == nil || matches != nil || strings.Contains(err.Error(), "panic") {
		t.Fatalf("crashed find = %+v, err = %v", matches, err)
	}
	file := get("valid.txt")
	if _, err := e.ReadSource(t.Context(), file, extract.Selector{Kind: "pages"}); !errors.Is(err, extract.ErrInvalidSelector) {
		t.Fatalf("wrong selector = %v", err)
	}
	if matches, err := e.FindSource(t.Context(), file, "fixture", 1); err != nil || len(matches) != 1 {
		t.Fatalf("find after failure = %+v, err = %v", matches, err)
	}
}

func TestReadBudgetShortRead(t *testing.T) {
	meter := extract.NewMeteredReaderAt(strings.NewReader("abcdefg"), 7, 3)
	buf := make([]byte, 6)
	if n, err := meter.ReadAt(buf, 0); n != 3 || err != extract.ErrBudgetExceeded || string(buf[:n]) != "abc" {
		t.Fatalf("short read n=%d, err=%v", n, err)
	}
	if n, err := meter.ReadAt(buf, 3); n != 0 || err != extract.ErrBudgetExceeded {
		t.Fatalf("over-budget read n=%d, err=%v", n, err)
	}
}

func TestSourceSelectorsSurviveIsolation(t *testing.T) {
	e, dir := testEngine(t)
	for _, tc := range []struct {
		name, family, contents, kind string
		start                        int
	}{
		{"note.html", "text", "<p>chapter</p><p>needle</p>", "blocks", 2},
		{"items.csv", "spreadsheet", "name,desc\nfirst,\"two\nlines\"\nsecond,needle\n", "rows", 3},
	} {
		ref := addFile(t, e, dir, tc.name, tc.contents)
		f, err := e.Store.GetFileByID(t.Context(), ref.FileID)
		if err != nil {
			t.Fatal(err)
		}
		sels := extract.SupportedSelectors(tc.family, filepath.Ext(tc.name))
		if len(sels) != 1 || sels[0] != tc.kind {
			t.Errorf("%s selectors = %v", tc.name, sels)
		}
		matches, err := e.FindSource(t.Context(), f, "needle", 1)
		if err != nil || len(matches) != 1 || matches[0].Selector.Kind != tc.kind || matches[0].Selector.Start != tc.start {
			t.Fatalf("%s find = %+v, err = %v", tc.name, matches, err)
		}
		out, err := e.ReadSource(t.Context(), f, matches[0].Selector)
		if err != nil || !strings.Contains(out.Content, "needle") {
			t.Fatalf("%s read = %+v, err = %v", tc.name, out, err)
		}
	}
}

func TestPDFBudgetStopsParser(t *testing.T) {
	e, dir := testEngine(t)
	// Sniff and trailer reads fit. Looking up the cross-reference table
	// would exceed this synthetic file's budget.
	doc := "%PDF-1.4\n" + strings.Repeat(" ", 1024) + "\nstartxref\n9\n%%EOF\n"
	ref := addFile(t, e, dir, "tiny-budget.pdf", doc)
	f, err := e.Store.GetFileByID(t.Context(), ref.FileID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	reply := sampleIsolated(ctx, sampleRequest{
		Root: dir, RelativePath: f.RelativePath, Signature: f.StatSignature,
		Budget: extract.Budget{MaxSourceBytes: 622},
	})
	if reply.Code != "extract_budget" {
		t.Fatalf("expected a bounded parser failure, got %+v", reply)
	}
}

func TestInteractivePDFReadsAndPartialSampling(t *testing.T) {
	// Generate a small two-page PDF with a real cross-reference table.
	stream := func(text string) string {
		data := "BT /F1 12 Tf 72 720 Td (" + text + ") Tj ET\n"
		return fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(data), data)
	}
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Count 2 /Kids [3 0 R 4 0 R] >>",
		"<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 5 0 R >> >> /Contents 6 0 R >>",
		"<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 5 0 R >> >> /Contents 7 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		stream("first"),
		stream("second"),
	}
	var doc, refs strings.Builder
	doc.WriteString("%PDF-1.4\n")
	for i, object := range objects {
		fmt.Fprintf(&refs, "%010d 00000 n \n", doc.Len())
		fmt.Fprintf(&doc, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	fmt.Fprintf(&doc, "xref\n0 8\n0000000000 65535 f \n%strailer\n<< /Size 8 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", refs.String(), doc.Len())
	e, dir := testEngine(t)
	ref := addFile(t, e, dir, "two.pdf", doc.String())
	f, err := e.Store.GetFileByID(t.Context(), ref.FileID)
	if err != nil {
		t.Fatal(err)
	}
	hits, err := e.FindSource(t.Context(), f, "second", 1)
	if err != nil || len(hits) != 1 || hits[0].Selector.Start != 2 {
		t.Fatalf("PDF match = %+v, err = %v", hits, err)
	}
	out, err := e.ReadSource(t.Context(), f, hits[0].Selector)
	if err != nil || out.Range.Start != 2 || !strings.Contains(out.Content, "second") {
		t.Fatalf("PDF read = %+v, err = %v", out, err)
	}
	req := sampleRequest{Root: dir, RelativePath: f.RelativePath, Signature: f.StatSignature, Budget: extract.DefaultBudget()}
	req.Budget.MaxPDFPages = 1
	first := sampleIsolated(t.Context(), req)
	if first.Sample == nil || !strings.Contains(first.Sample.Text, "first") {
		t.Fatalf("first page = %+v", first)
	}
	req.Budget.MaxPDFPages = 2
	req.Budget.MaxSourceBytes = first.Sample.SourceBytesRead
	partial := sampleIsolated(t.Context(), req)
	if partial.Sample == nil || !partial.Sample.Truncated || partial.Sample.Ranges[0].End != 1 || partial.Sample.Text != first.Sample.Text {
		t.Fatalf("partial sample = %+v, code = %s", partial.Sample, partial.Code)
	}
}
