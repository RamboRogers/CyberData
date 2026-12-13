// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTextSampleReadAndFind(t *testing.T) {
	p := filepath.Join(t.TempDir(), "notes.md")
	content := "# Electrical Panel Quote\nLine 2 details.\nLine 3 more text.\nLine 4 deposit is refundable within 14 days.\nLine 5 closing.\n"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, _ := f.Stat()

	res, err := SampleFile(f, st.Size(), "notes.md", DefaultBudget())
	if err != nil {
		t.Fatalf("SampleFile: %v", err)
	}
	if res.Facts["title"] != "Electrical Panel Quote" {
		t.Fatalf("unexpected title: %v", res.Facts["title"])
	}

	ro, err := ReadRange(f, st.Size(), "notes.md", Selector{Kind: "lines", Start: 4, Count: 2})
	if err != nil {
		t.Fatalf("ReadRange: %v", err)
	}
	if !strings.Contains(ro.Content, "deposit is refundable") {
		t.Fatalf("unexpected ReadRange content: %q", ro.Content)
	}

	hits, err := FindInFile(f, st.Size(), "notes.md", "refundable", 5)
	if err != nil || len(hits) != 1 || hits[0].Locator != "line 4" {
		t.Fatalf("FindInFile unexpected: err=%v hits=%+v", err, hits)
	}
}

func TestDOCXSampleAndFind(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sample.docx")
	zf, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	w1, _ := zw.Create("word/document.xml")
	_, _ = w1.Write([]byte(`<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>Roof Warranty Agreement</w:t></w:r></w:p><w:p><w:r><w:t>Warranty transfers to the next owner upon sale.</w:t></w:r></w:p></w:body></w:document>`))
	_ = zw.Close()
	_ = zf.Close()

	f, _ := os.Open(p)
	defer f.Close()
	st, _ := f.Stat()
	res, err := SampleFile(f, st.Size(), "sample.docx", DefaultBudget())
	if err != nil {
		t.Fatalf("SampleFile docx: %v", err)
	}
	if res.Facts["title"] != "Roof Warranty Agreement" {
		t.Fatalf("unexpected docx title: %v", res.Facts["title"])
	}
	hits, err := FindInFile(f, st.Size(), "sample.docx", "next owner", 5)
	if err != nil || len(hits) != 1 {
		t.Fatalf("FindInFile docx: err=%v hits=%+v", err, hits)
	}
}
