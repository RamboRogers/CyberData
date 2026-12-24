// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestBootstrapModelLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.yaml")
	const raw = `models:
  summarizer:
    active_profile: chat
    profiles:
      chat:
        model: demo
        endpoint: http://localhost:8000
        adapter: openai_chat
        limits: {pdf_tokens: 4096, max_retries: 0}
  embeddings:
    active_profile: embed
    profiles:
      embed:
        model: vectors
        endpoint: http://localhost:8000
        adapter: openai_embeddings
        limits: {vision_concurrency: 1}
`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := &Service{Store: st, Config: cfg}
	ctx := t.Context()
	if err := s.BootstrapFromConfig(ctx); err == nil {
		t.Fatal("invalid embedding limits accepted")
	}
	if settings, err := st.GetSettings(ctx); err != nil || settings.ConfigRevision != 1 {
		t.Fatal(settings, err)
	}
	delete(cfg.Models.Embeddings.Profiles["embed"].Limits, "vision_concurrency")
	if err := s.BootstrapFromConfig(ctx); err != nil {
		t.Fatal(err)
	}
	cfg.Models.Summarizer.Profiles["chat"].Limits["pdf_tokens"] = -1
	if err := s.BootstrapFromConfig(ctx); err != nil {
		t.Fatal("reapplied YAML after bootstrap", err)
	}
	p, err := st.GetLatestProfileByID(ctx, "summarizer", "chat")
	if err != nil || p.Limits().PDFTokens != 4096 || p.Limits().MaxRetries != 0 || p.Limits().SummaryTokens != 400 {
		t.Fatal(p, err)
	}
}

func TestBootstrapValidatesExclusionsBeforeWriting(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := &Service{Store: st, Config: config.Defaults()}
	s.Config.Roots = []config.RootConfig{{ID: "records", Path: t.TempDir()}}
	ctx := t.Context()
	for _, paths := range [][]string{{"../private"}, {"private", "private"}} {
		s.Config.Roots[0].ExcludeSubfolders = paths
		if err := s.BootstrapFromConfig(ctx); err == nil {
			t.Fatalf("accepted invalid exclusions %v", paths)
		}
		if settings, err := st.GetSettings(ctx); err != nil || settings.ConfigRevision != 1 {
			t.Fatal("invalid policy partially applied", settings, err)
		}
	}
	s.Config.Roots[0].ExcludeSubfolders = []string{"private"}
	if err := s.BootstrapFromConfig(ctx); err != nil {
		t.Fatal(err)
	}
	if paths, err := st.ExclusionPaths(ctx, "records"); err != nil || len(paths) != 1 || paths[0] != "private" {
		t.Fatal(paths, err)
	}
}

func TestBootstrapModelCredentials(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.yaml")
	const raw = `models:
  summarizer:
    profiles:
      chat:
        model: demo
        endpoint: http://localhost:8000
        adapter: openai_chat
        api_key: "demo-private-token"
  embeddings:
    profiles:
      embed:
        model: vectors
        endpoint: http://localhost:8000
        adapter: openai_embeddings
        api_key_env: LEGACY_EMBED_KEY
`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := json.Marshal(cfg); err != nil || strings.Contains(string(data), "demo-private-token") {
		t.Fatal("config JSON must omit keys", err)
	}
	initial, err := bootstrapModels(cfg.Models)
	if err != nil || len(initial) != 2 || initial[0].profile.Options["api_key"] != "demo-private-token" || initial[1].profile.Options["api_key_env"] != "LEGACY_EMBED_KEY" {
		t.Fatal("missing model credentials", err)
	}
	profiles := cfg.Models.Summarizer.Profiles
	chat := profiles["chat"]
	for _, bad := range []config.ModelProfileConfig{
		{APIKey: chat.APIKey, APIKeyEnv: "LEGACY_KEY"},
		{APIKey: chat.APIKey, Options: map[string]any{"api_key_env": "LEGACY_KEY"}},
		{Options: map[string]any{"api_key": chat.APIKey}},
		{APIKey: chat.APIKey + "\r\nHeader"},
		{APIKey: strings.Repeat("x", 4097)},
	} {
		bad.Model, bad.Adapter, bad.Endpoint = chat.Model, chat.Adapter, chat.Endpoint
		profiles["chat"] = bad
		if _, err := bootstrapModels(cfg.Models); err == nil || strings.Contains(err.Error(), chat.APIKey) {
			t.Fatal("invalid credentials must fail without exposing the key")
		}
	}
}
