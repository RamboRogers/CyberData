// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/extract"
	"github.com/RamboRogers/cyberdata/v2/internal/indexer"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "__sample" {
		if err := indexer.RunSampleHelper(os.Stdin, os.Stdout); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestSourceReadsRespectRevisionAndScope(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg, mc := config.Defaults(), models.NewClient()
	eng := indexer.NewEngine(st, mc, cfg, nil)
	svc := New(st, mc, eng, cfg)
	root, err := st.AddRoot(ctx, "notes", t.TempDir(), "Notes", "", "test")
	if err != nil {
		t.Fatal(err)
	}
	// The database and agent-facing API use slash-separated paths even on Windows.
	const relative = "Project files/打合せ.txt"
	path := filepath.Join(root.AbsolutePath, filepath.FromSlash(relative))
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("one\ntwo\nthree\nfour\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := eng.ScanRoot(ctx, root.RootID, "manual"); err != nil {
		t.Fatal(err)
	}
	files, err := st.ListFilesInRoot(ctx, root.RootID)
	if err != nil || len(files) != 1 {
		t.Fatalf("files = %v, err = %v", files, err)
	}
	f := files[0]
	if f.RelativePath != relative || f.AbsolutePath != path {
		t.Fatalf("unexpected indexed paths: %q, %q", f.RelativePath, f.AbsolutePath)
	}
	find := FindInFileRequest{FileID: f.FileID, Query: "three", MaxHits: 1}
	read := ReadFileRequest{FileID: f.FileID, FileRevision: f.FileRevision, Selector: extract.Selector{Kind: "lines", Start: 2, Count: 2}}
	hits, err := svc.FindInFile(ctx, find)
	if err != nil || len(hits.Matches) != 1 || hits.Matches[0].Locator != "line 3" || hits.FileRevision != read.FileRevision {
		t.Fatalf("find = %+v, err = %v", hits, err)
	}
	out, err := svc.ReadFile(ctx, read)
	if err != nil || out.Content != "two\nthree" || out.NextSelector == nil || out.NextSelector.Start != 4 {
		t.Fatalf("read = %+v, err = %v", out, err)
	}
	find.Query = "does not match"
	if hits, err := svc.FindInFile(ctx, find); err != nil || hits.Matches == nil || len(hits.Matches) != 0 {
		t.Fatalf("no matches = %+v, err = %v", hits, err)
	}
	find.AllowedRoots = []string{"other"}
	if _, err := svc.FindInFile(ctx, find); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("wrong scope find = %v", err)
	}
	find.AllowedRoots = nil
	if err := os.WriteFile(path, []byte("different file contents"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.FindInFile(ctx, find); !errors.Is(err, store.ErrRevisionConflict) {
		t.Fatalf("stale find = %v", err)
	}
	if _, err := svc.ReadFile(ctx, read); !errors.Is(err, store.ErrRevisionConflict) {
		t.Fatalf("stale read = %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReadFile(ctx, read); err == nil || strings.Contains(err.Error(), path) {
		t.Fatalf("missing source should have a redacted error, got %v", err)
	}
}
