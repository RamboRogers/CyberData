// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/indexer"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestModelBootstrapAndRestart(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	raw := `models:
  embeddings:
    active_profile: a
    fallback_profiles: [c, b]
    profiles:
      a: {model: a, adapter: openai_embeddings, endpoint: 'http://localhost:8000'}
      b: {model: b, adapter: openai_embeddings, endpoint: 'http://localhost:8001/v1'}
      c: {model: c, adapter: nemotron_v2, endpoint: 'http://localhost:8002'}
  summarizer:
    active_profile: chat
    fallback_profiles: [backup]
    profiles:
      chat: {model: chat, adapter: openai_chat, endpoint: 'http://localhost:8000'}
      backup: {model: backup, adapter: openai_chat, endpoint: 'http://localhost:8001', modalities: [text,image]}
      saved: {model: saved, adapter: openai_chat, endpoint: 'http://localhost:8002'}
`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Roots = []config.RootConfig{{ID: "r", Path: t.TempDir(), AllowContent: true}}
	open := func() *Service {
		t.Helper()
		st, err := store.Open(filepath.Join(dir, "index.db"))
		if err != nil {
			t.Fatal(err)
		}
		mc := models.NewClient()
		return New(st, mc, indexer.NewEngine(st, mc, cfg, nil), cfg)
	}
	s := open()
	defer func() { s.Store.Close() }()
	for _, bad := range [][]string{{"missing"}, {"a"}, {"c", "c"}} {
		cfg.Models.Embeddings.FallbackProfiles = bad
		if err := s.BootstrapFromConfig(ctx); err == nil {
			t.Fatalf("accepted bad fallbacks %v", bad)
		}
		st, err := s.Store.GetSettings(ctx)
		if err != nil || st.ConfigRevision != 1 {
			t.Fatal("failed bootstrap wrote partial settings", st, err)
		}
	}
	cfg.Models.Embeddings.FallbackProfiles = []string{"c", "b"}
	if err := s.BootstrapFromConfig(ctx); err != nil {
		t.Fatal(err)
	}
	routes, err := s.Store.ModelChain(ctx, "")
	if err != nil || len(routes) != 5 {
		t.Fatal(routes, err)
	}
	for i, want := range []string{"a", "c", "b", "chat", "backup"} {
		p := routes[i]
		grant, err := s.Store.ActiveGrant(ctx, "r", p.ProfileRowID)
		if err != nil || p.ModelID != want || grant != "selected_content" {
			t.Fatalf("route %d: %+v %s %v", i, p, grant, err)
		}
	}
	if !models.SupportsVision(routes[4]) || routes[1].Endpoint != "http://localhost:8002/v2/embed" {
		t.Fatal("lost adapter path or modalities", routes)
	}
	view, err := s.GetModelConfig(ctx)
	if err != nil || len(view.Profiles) != 6 {
		t.Fatal(view, err)
	}
	if _, err := s.DeleteModelProfile(ctx, view.ConfigRevision, routes[0].ProfileRowID, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddFolder(ctx, AddFolderRequest{ConfigRevision: view.ConfigRevision, Path: t.TempDir(), AllowContent: true}, "test"); !errors.Is(err, store.ErrRevisionConflict) {
		t.Fatal("granted content to a changed list of recipients", err)
	}
	if err := s.Store.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	if err := s.BootstrapFromConfig(ctx); err != nil {
		t.Fatal(err)
	}
	view, err = s.GetModelConfig(ctx)
	if err != nil || len(view.Profiles) != 5 || *view.ActiveEmbeddings != routes[1].ProfileRowID ||
		!slices.Equal(view.EmbeddingsFallbacks, []int64{routes[2].ProfileRowID}) ||
		!slices.Equal(view.SummarizerFallbacks, []int64{routes[4].ProfileRowID}) {
		t.Fatalf("restart changed settings: %+v %v", view, err)
	}
}

func TestSemanticFallbackUsesOnlyItsOwnGeneration(t *testing.T) {
	s, dir := newServiceFixture(t)
	ctx := t.Context()
	var recovering atomic.Bool
	var failed atomic.Bool
	seen := make(chan string, 32)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		seen <- body.Model
		switch {
		case failed.Load(), body.Model == "main" && !recovering.Load():
			w.WriteHeader(503)
		case body.Model == "wrong":
			fmt.Fprint(w, `{"data":[{"index":0,"embedding":[0,1]}]}`) // incompatible with its own 3D documents
		case body.Model == "backup":
			fmt.Fprint(w, `{"data":[{"index":0,"embedding":[0,1]}]}`)
		default:
			fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1,0,0]}]}`)
		}
	}))
	defer provider.Close()
	for _, name := range []string{"alpha.txt", "bravo.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("text"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Engine.ScanRoot(ctx, "r", "manual"); err != nil {
		t.Fatal(err)
	}
	files, err := s.Store.ListFilesInRoot(ctx, "r")
	if err != nil || len(files) != 2 {
		t.Fatal(files, err)
	}
	var ids, generations []int64
	for i, name := range []string{"main", "wrong", "backup", "unused"} {
		dims := 3
		placement := "fallback"
		if i == 0 {
			placement = "primary"
		} else if name == "backup" {
			dims = 2
		}
		p, err := s.AddModelProfile(ctx, 0, store.ModelProfile{
			ProfileID: name, ModelID: name, Adapter: "openai_embeddings", Endpoint: provider.URL,
			Role: "embeddings", Approved: true,
		}, placement, "test")
		if err != nil {
			t.Fatal(err)
		}
		g, err := s.Store.EnsureEmbeddingGeneration(ctx, p.ProfileRowID, name, dims, "fn", "sum", "q")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, p.ProfileRowID)
		generations = append(generations, g.GenerationID)
		for _, f := range files {
			vec := make([]float32, dims)
			if f.Filename == "alpha.txt" {
				vec[0] = 1
			} else {
				vec[1] = 1
			}
			blob, _ := store.NormalizeAndEncode(vec)
			if err := s.Store.SaveFilenameVector(ctx, f.FileRowID, f.FileRevision, g.GenerationID, dims, "hash", blob); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Store.ActivateGeneration(ctx, g.GenerationID); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(want ...string) {
		t.Helper()
		var got []string
		for len(seen) > 0 {
			got = append(got, <-seen)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("models called %v, want %v", got, want)
		}
	}
	// A client-supplied root outside the allowed set must not even send a
	// semantic query to a model with vectors only in that root.
	restricted, err := s.SearchFiles(ctx, SearchRequest{Query: "alpha", RootID: "r", AllowedRoots: []string{"other"}})
	if err != nil || restricted.TotalCandidates != 0 || len(restricted.Results) != 0 {
		t.Fatalf("unexpected scoped result: %+v, err %v", restricted, err)
	}
	expect()
	req := SearchRequest{Query: "alpha", Mode: "semantic", Limit: 1}
	page, err := s.SearchFiles(ctx, req)
	if err != nil || len(page.Results) != 1 || page.Results[0].Filename != "bravo.txt" || *page.Results[0].EmbeddingGeneration != generations[2] ||
		!strings.Contains(page.DegradationReason, "backup") || page.NextCursor == "" {
		t.Fatal(page, err)
	}
	expect("main", "wrong", "backup")
	probe, err := s.TestModelProfile(ctx, ids[1])
	if err != nil || probe.OK || !strings.Contains(probe.Detail, "index expects 3") {
		t.Fatalf("incompatible index appeared healthy: %+v %v", probe, err)
	}
	expect("wrong")
	req.Cursor = page.NextCursor
	page, err = s.SearchFiles(ctx, req)
	if err != nil || len(page.Results) != 1 || page.Results[0].Filename != "alpha.txt" || page.NextCursor != "" {
		t.Fatal("fallback cursor did not advance", page, err)
	}
	expect("main", "wrong", "backup")
	req.Cursor = ""
	recovering.Store(true)
	page, err = s.SearchFiles(ctx, req)
	if err != nil || len(page.Results) != 1 || page.Results[0].Filename != "alpha.txt" || *page.Results[0].EmbeddingGeneration != generations[0] {
		t.Fatal("primary did not recover", page, err)
	}
	expect("main")
	failed.Store(true)
	req.Mode = "hybrid"
	page, err = s.SearchFiles(ctx, req)
	if err != nil || page.EffectiveMode != "keyword" || len(page.Results) != 1 {
		t.Fatal("keyword fallback failed", page, err)
	}
	expect("main", "wrong", "backup", "unused")
	if _, err := s.DeleteModelProfile(ctx, 0, ids[0], "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TestModelProfile(ctx, ids[0]); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("deleted model is still reachable")
	}
	if err := s.SetFolderNamesOnly(ctx, "r", "", true, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SearchFiles(ctx, req); err != nil {
		t.Fatal(err)
	}
	expect()
	if err := s.SetFolderNamesOnly(ctx, "r", "", false, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetModelChain(ctx, 0, "embeddings", nil, "test"); err != nil {
		t.Fatal(err)
	}
	page, err = s.SearchFiles(ctx, req)
	if err != nil || page.EffectiveMode != "keyword" {
		t.Fatal(page, err)
	}
	expect()
}
