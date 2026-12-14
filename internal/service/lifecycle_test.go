// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"fmt"
	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/indexer"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
	"os"
	"path/filepath"
	"testing"
)

func newServiceFixture(t *testing.T) (*Service, string) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg, mc := config.Defaults(), models.NewClient()
	e := indexer.NewEngine(st, mc, cfg, nil)
	root, err := st.AddRoot(t.Context(), "r", t.TempDir(), "Test root", "", "test")
	if err != nil {
		t.Fatal(err)
	}
	return New(st, mc, e, cfg), root.AbsolutePath
}

func TestReconcileRenameAfterPreview(t *testing.T) {
	svc, dir := newServiceFixture(t)
	ctx := t.Context()
	path := filepath.Join(dir, "old.txt")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := svc.Engine.ScanRoot(ctx, "r", "manual"); err != nil {
		t.Fatal(err)
	}
	files, err := svc.Store.ListFilesInRoot(ctx, "r")
	if err != nil || len(files) != 1 {
		t.Fatal(err)
	}
	f := files[0]
	if err := svc.Store.SaveSampleAndFacts(ctx, f.FileRowID, f.FileRevision, store.SampleRecord{Method: "text", Ranges: []store.SampleRange{}, SampleHash: "hash", ExtractorVersion: "one", SampleText: "old"}, map[string]any{"title": "old title"}, "ready"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, filepath.Join(dir, "new.txt")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Engine.ScanRoot(ctx, "r", "manual"); err != nil {
		t.Fatal(err)
	}
	det, err := svc.InspectFile(ctx, f.FileID, nil)
	if err != nil || det.File.Filename != "new.txt" || det.File.FileRevision != 2 || det.Sample != nil || len(det.File.Facts) > 0 {
		t.Fatalf("rename lost stable ID or retained stale facts: %+v %v", det, err)
	}
}

func TestRecentPagesRespectExclusions(t *testing.T) {
	svc, dir := newServiceFixture(t)
	ctx := t.Context()
	if err := os.Mkdir(filepath.Join(dir, "ignored"), 0700); err != nil {
		t.Fatal(err)
	}
	for i := range 15 {
		name := fmt.Sprintf("note-%02d.txt", i)
		if i >= 7 {
			name = filepath.Join("ignored", name)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte("note"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.Engine.ScanRoot(ctx, "r", "manual"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Store.AddExclusion(ctx, "r", "ignored", "test"); err != nil {
		t.Fatal(err)
	}
	var ids = map[string]bool{}
	req := SearchRequest{Limit: 3}
	for range 4 {
		page, err := svc.SearchFiles(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		for _, card := range page.Results {
			if ids[card.FileID] || filepath.Dir(card.RelativePath) != "." {
				t.Fatal(card)
			}
			ids[card.FileID] = true
		}
		if page.NextCursor == "" {
			break
		}
		req.Cursor = page.NextCursor
	}
	if len(ids) != 7 {
		t.Fatalf("wanted 7 results, got %d", len(ids))
	}
}

func TestNewModelNeedsFolderConsent(t *testing.T) {
	svc, _ := newServiceFixture(t)
	ctx := t.Context()
	activate := func(name string) int64 {
		t.Helper()
		prof, err := svc.Store.UpsertModelProfile(ctx, store.ModelProfile{ProfileID: name, Role: "summarizer", Adapter: "openai_chat", Endpoint: "http://example.invalid", ModelID: name, Approved: true}, "test")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.SetActiveModelProfile(ctx, 0, "summarizer", prof.ProfileRowID, "test"); err != nil {
			t.Fatal(err)
		}
		return prof.ProfileRowID
	}
	old := activate("one")
	if err := svc.SetFolderContentPermission(ctx, "r", old, true, "test"); err != nil {
		t.Fatal(err)
	}
	root, err := svc.AddFolder(ctx, AddFolderRequest{Path: t.TempDir(), NamesOnly: true, AllowContent: true}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if grant, ok, err := svc.Store.GetRootGrant(ctx, root.RootID, old); err != nil || !ok || grant != "names_metadata" {
		t.Fatalf("names only: %q %v", grant, err)
	}
	next := activate("two")
	grant, ok, err := svc.Store.GetRootGrant(ctx, "r", next)
	if err != nil || !ok || grant != "names_metadata" {
		t.Fatalf("unexpected grant for new endpoint: %q %v", grant, err)
	}
	if err := svc.SetFolderContentPermission(ctx, "r", old, true, "test"); err == nil {
		t.Fatal("stale selection must not grant content")
	}
	if err := svc.SetFolderContentPermission(ctx, "r", next, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetFolderContentPermission(ctx, "r", 0, false, "test"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{old, next} {
		if grant, _, err := svc.Store.GetRootGrant(ctx, "r", id); err != nil || grant != "names_metadata" {
			t.Fatalf("old grant still effective: %q %v", grant, err)
		}
	}
}
