// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestEmptyFilesNeverReachCurationOrQueue(t *testing.T) {
	e, dir := testEngine(t)
	ctx := t.Context()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}))
	defer server.Close()
	activate(t, e, "summarizer", "openai_chat", server.URL)
	emb := activate(t, e, "embeddings", "nemotron_v2", server.URL)
	if _, err := e.Store.EnsureEmbeddingGeneration(ctx, emb.ProfileRowID, "fixture", 2, filenameRecipe, summaryRecipe, queryRecipe); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"blank.pdf", "photo.jpg", "note.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.ScanRoot(ctx, "r", "manual"); err != nil {
		t.Fatal(err)
	}
	files, err := e.Store.ListFilesInRoot(ctx, "r")
	if err != nil || len(files) != 0 || calls.Load() != 0 {
		t.Fatalf("empty files indexed=%d, model calls=%d, err=%v", len(files), calls.Load(), err)
	}
	if stats, err := e.Store.GetQueueStats(ctx); err != nil || stats.Queued+stats.Leased+stats.Done+stats.Dead != 0 {
		t.Fatalf("empty-file jobs %+v, %v", stats, err)
	}
	groups := buildGroups([]store.FileRecord{{FileFamily: "pdf", Filename: "empty.pdf", RelativePath: "empty.pdf"}, {FileFamily: "pdf", Filename: "real.pdf", RelativePath: "real.pdf", SizeBytes: 42}}, nil, nil)
	if len(groups) != 1 || len(groups[0].Files) != 1 || len(groups[0].SampleNames) != 1 || groups[0].SampleNames[0] != "real.pdf" {
		t.Fatalf("empty file in curator examples: %+v", groups)
	}
}

func TestTruncateAndRefillReconcilesInventory(t *testing.T) {
	e, dir := testEngine(t)
	ctx := t.Context()
	path := filepath.Join(dir, "draft.pdf")
	scan := func(data string, seen, removed int) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := e.ScanRoot(ctx, "r", "manual"); err != nil {
			t.Fatal(err)
		}
		run, err := e.Store.LatestScanRun(ctx, "r")
		if err != nil || run == nil || run.Status != "complete" || run.FilesSeen != seen || run.FilesDeleted != removed {
			t.Fatalf("scan %+v, err=%v", run, err)
		}
		if files, err := e.Store.ListFilesInRoot(ctx, "r"); err != nil || len(files) != seen {
			t.Fatalf("file count %d, err=%v", len(files), err)
		}
		if source, err := os.ReadFile(path); err != nil || string(source) != data {
			t.Fatalf("source modified: %v", err)
		}
	}
	scan("", 0, 0)
	scan("sample", 1, 0)
	files, err := e.Store.ListFilesInRoot(ctx, "r")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Store.EnqueueJob(ctx, files[0].FileRowID, files[0].FileRevision, "refresh_file", "extract_titles:p1"); err != nil {
		t.Fatal(err)
	}
	scan("", 0, 1)
	if q, err := e.Store.GetQueueStats(ctx); err != nil || q.Queued != 0 {
		t.Fatalf("truncated file left queued %+v, err=%v", q, err)
	}
	scan("", 0, 0)
	scan("restored", 1, 0)
}
