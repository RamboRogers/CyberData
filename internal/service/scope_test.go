// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestScopedSearchAndStatus(t *testing.T) {
	s, dir := newServiceFixture(t)
	ctx := t.Context()
	other, err := s.Store.AddRoot(ctx, "other", t.TempDir(), "Private folder", "", "test")
	if err != nil {
		t.Fatal(err)
	}

	add := func(id, base, path string) string {
		t.Helper()
		f, err := s.Store.UpsertFileInventory(ctx, store.FileRecord{
			RootID: id, RelativePath: path, AbsolutePath: filepath.Join(base, path),
			Filename: filepath.Base(path), FileFamily: "text", SizeBytes: 10, StatSignature: "sig",
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Store.EnqueueJob(ctx, f.FileRowID, f.FileRevision, "refresh_file", "extract_titles:p1"); err != nil {
			t.Fatal(err)
		}
		return f.FileID
	}
	shared := add("r", dir, "report.txt")
	excluded := add("r", dir, "hidden/report.txt")
	private := add("other", other.AbsolutePath, "report.txt")
	if _, err := s.Store.AddExclusion(ctx, "r", "hidden", "test"); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.UpdateRootHealth(ctx, "other", "degraded", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.AddModelProfile(ctx, 0, store.ModelProfile{
		ProfileID: "private-chat", Role: "summarizer", Approved: true, Adapter: "openai_chat",
		ModelID: "test", Endpoint: "https://private.invalid/v1/chat/completions",
	}, "primary", "test"); err != nil {
		t.Fatal(err)
	}

	scope := []string{"r", "unregistered"}
	for _, query := range []string{"", "report"} {
		req := SearchRequest{Query: query, Mode: "keyword", AllowedRoots: scope}
		page, err := s.SearchFiles(ctx, req)
		if err != nil || len(page.Results) != 1 || page.Results[0].FileID != shared || page.TotalCandidates != 1 || page.NextCursor != "" {
			t.Fatalf("query %q returned %+v, err %v", query, page, err)
		}
		req.RootID = "other"
		if page, err := s.SearchFiles(ctx, req); err != nil || len(page.Results) != 0 || page.TotalCandidates != 0 {
			t.Fatalf("root_id widened search: %+v, err %v", page, err)
		}
	}
	if _, err := s.InspectFile(ctx, shared, scope); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{excluded, private} {
		if _, err := s.InspectFile(ctx, id, scope); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("out-of-scope inspect: %v", err)
		}
		if _, err := s.ReadFile(ctx, ReadFileRequest{FileID: id, AllowedRoots: scope}); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("out-of-scope read: %v", err)
		}
		if _, err := s.FindInFile(ctx, FindInFileRequest{FileID: id, Query: "report", AllowedRoots: scope}); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("out-of-scope find: %v", err)
		}
	}

	local, err := s.GetIndexStatus(ctx, nil)
	if err != nil || local.TotalFiles != 2 || local.Queue.Queued != 2 || local.Status != "degraded" ||
		local.BinaryPath == "" || local.SocketPath == "" || local.ActiveSummarizer == nil {
		t.Fatalf("unexpected local status: %+v, err %v", local, err)
	}
	status, err := s.GetIndexStatus(ctx, scope)
	if err != nil || status.TotalFiles != 1 || status.Queue.Queued != 1 || status.Status != "indexing" ||
		len(status.Roots) != 1 || status.Roots[0].RootID != "r" {
		t.Fatalf("unexpected scoped status: %+v, err %v", status, err)
	}
	data, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"Private folder", "private-chat", "private.invalid", "binary_path", "socket_path",
		"listen_addr", "model_routes", "model_health", "config_revision", "db_size_bytes"} {
		if strings.Contains(string(data), forbidden) {
			t.Errorf("scoped status contains %q: %s", forbidden, data)
		}
	}

	// Removal takes effect without waiting for a cleanup worker.
	if err := s.Store.MarkRootForRemoval(ctx, "r", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InspectFile(ctx, shared, scope); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("removed folder remained visible: %v", err)
	}
	status, err = s.GetIndexStatus(ctx, scope)
	if err != nil || status.TotalFiles != 0 || status.Queue.Queued != 0 || len(status.Roots) != 0 || status.Status != "ready" {
		t.Fatalf("removed scope inherited other activity: %+v, err %v", status, err)
	}
}
