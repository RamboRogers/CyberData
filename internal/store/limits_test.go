// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"path/filepath"
	"testing"
)

func TestLimitsBoundsAndDefaults(t *testing.T) {
	p := ModelProfile{Role: "summarizer"}
	want := ModelLimits{
		TimeoutSeconds: 120, MaxRetries: 4, VisionConcurrency: 2,
		PDFPageTimeoutSeconds: 60, PDFDocumentTimeoutSeconds: 150, InteractiveTimeoutSeconds: 90,
		SummaryTokens: 400, PDFTokens: 3072, CuratorTokens: 3072,
	}
	if got := p.Limits(); got != want {
		t.Fatal(got)
	}
	for _, tc := range []struct {
		key      string
		min, max int
	}{
		{"timeout_seconds", 5, 150}, {"max_retries", 0, 4}, {"vision_concurrency", 1, 4},
		{"pdf_page_timeout_seconds", 5, 120}, {"pdf_document_timeout_seconds", 10, 150},
		{"interactive_timeout_seconds", 5, 120}, {"summary_tokens", 64, 4096},
		{"pdf_tokens", 128, 8192}, {"curator_tokens", 128, 8192},
	} {
		for _, val := range []int{tc.min - 1, tc.min, tc.max, tc.max + 1} {
			valid := val >= tc.min && val <= tc.max
			input := map[string]any{tc.key: val}
			if err := ValidateModelLimits(p.Role, input); (err == nil) != valid {
				t.Fatalf("%s=%d: %v", tc.key, val, err)
			}
			valid = valid && (tc.key == "timeout_seconds" || tc.key == "max_retries")
			if err := ValidateModelLimits("embeddings", input); (err == nil) != valid {
				t.Fatalf("embeddings %s=%d: %v", tc.key, val, err)
			}
		}
	}
}

func TestLimitsPreserveProfileAndIndexAcrossRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "index.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_, err = st.AddRoot(ctx, "r", t.TempDir(), "Test", "", "test")
	if err != nil {
		t.Fatal(err)
	}
	model := ModelProfile{
		Role: "embeddings", Adapter: "openai_embeddings", Approved: true, ProfileID: "encoder",
		ModelID: "test", Endpoint: "https://model.test/v1/embeddings",
		Options: map[string]any{"api_key_env": "MY_EXISTING_KEY", "limits": map[string]any{"max_retries": 1}},
	}
	p, err := st.AddModelProfile(ctx, 0, model, "primary", "test")
	if err != nil {
		t.Fatal(err)
	}
	gen, err := st.EnsureEmbeddingGeneration(ctx, p.ProfileRowID, "space", 3, "filename", "summary", "query")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetActiveGrants(ctx, "r", p.ProfileRowID, true, "test"); err != nil {
		t.Fatal(err)
	}
	settings, err := st.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	newRev, err := st.SetModelLimits(ctx, settings.ConfigRevision, p.ProfileRowID, map[string]any{"timeout_seconds": 130, "max_retries": 0}, "test")
	if err != nil || newRev != settings.ConfigRevision+1 {
		t.Fatal(newRev, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	chain, err := reopened.ModelChain(ctx, p.Role)
	if err != nil || len(chain) != 1 {
		t.Fatal(chain, err)
	}
	got := chain[0]
	if got.ProfileRowID != p.ProfileRowID || got.ProfileRevision != p.ProfileRevision || got.Options["api_key_env"] != "MY_EXISTING_KEY" ||
		got.Limits().MaxRetries != 0 || got.Limits().TimeoutSeconds != 130 {
		t.Fatalf("unexpected profile after restart: %+v", got)
	}
	if g, err := reopened.EmbeddingTarget(ctx, p.ProfileRowID); err != nil || g == nil || g.GenerationID != gen.GenerationID {
		t.Fatal(g, err)
	}
	if grant, err := reopened.ActiveGrant(ctx, "r", p.ProfileRowID); err != nil || grant != "selected_content" {
		t.Fatal(grant, err)
	}
	if audit, err := reopened.ListAuditEvents(ctx, 1); err != nil || len(audit) != 1 || audit[0].Action != "set_model_limits" || audit[0].ConfigRevision != newRev {
		t.Fatal(audit, err)
	}
}
