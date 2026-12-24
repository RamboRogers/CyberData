// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

func TestModelCredentialEdits(t *testing.T) {
	ctx := t.Context()
	st, err := Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.AddRoot(ctx, "r", t.TempDir(), "Test", "", "test"); err != nil {
		t.Fatal(err)
	}
	p, err := st.AddModelProfile(ctx, 0, ModelProfile{
		Role: "embeddings", Adapter: "openai_embeddings", Approved: true, ProfileID: "encoder",
		ModelID: "test", Endpoint: "https://model.test/v1/embeddings",
		Options: map[string]any{"limits": map[string]any{"max_retries": 1}},
	}, "primary", "test")
	if err != nil {
		t.Fatal(err)
	}
	id := p.ProfileRowID
	gen, err := st.EnsureEmbeddingGeneration(ctx, id, "space", 3, "filename", "summary", "query")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetActiveGrants(ctx, "r", id, true, "test"); err != nil {
		t.Fatal(err)
	}
	settings, err := st.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rev := settings.ConfigRevision
	if _, err := st.SetModelCredentials(ctx, 0, id, "token", "", "test"); err == nil {
		t.Fatal("accepted missing revision")
	}
	if _, err := st.SetModelCredentials(ctx, rev, id, "token", "VARIABLE", "test"); err == nil {
		t.Fatal("accepted conflicting credentials")
	}
	for _, tc := range []struct{ key, env string }{
		{"first-token", ""}, {"second-token", ""}, {"", "CYBERDATA_MODEL_TOKEN"}, {"third-token", ""}, {"", ""},
	} {
		next, err := st.SetModelCredentials(ctx, rev, id, tc.key, tc.env, "test")
		if err != nil || next != rev+1 {
			t.Fatal(next, err)
		}
		if _, err := st.SetModelCredentials(ctx, rev, id, "stale", "", "test"); !errors.Is(err, ErrRevisionConflict) {
			t.Fatal("expected stale revision rejection", err)
		}
		rev = next
		chain, err := st.ModelChain(ctx, p.Role)
		if err != nil || len(chain) != 1 {
			t.Fatal("missing active profile", err)
		}
		got := chain[0]
		if got.ProfileRowID != id || got.ProfileRevision != p.ProfileRevision || got.Endpoint != p.Endpoint || got.Limits().MaxRetries != 1 {
			t.Fatal("credential edit altered profile identity or limits")
		}
		for field, want := range map[string]string{"api_key": tc.key, "api_key_env": tc.env} {
			value, ok := got.Options[field]
			if ok != (want != "") || ok && value != want {
				t.Fatal("unexpected credential setting", field)
			}
		}
		if g, err := st.EmbeddingTarget(ctx, id); err != nil || g == nil || g.GenerationID != gen.GenerationID {
			t.Fatal(g, err)
		}
		if grant, err := st.ActiveGrant(ctx, "r", id); err != nil || grant != "selected_content" {
			t.Fatal(grant, err)
		}
		audit, err := st.ListAuditEvents(ctx, 1)
		if err != nil || len(audit) != 1 || audit[0].Action != "set_model_credentials" || audit[0].TargetID != fmt.Sprintf("profile:%d", id) || audit[0].ConfigRevision != rev {
			t.Fatal("expected redacted credential audit entry", err)
		}
	}
	rev, _, err = st.DeleteModelProfile(ctx, rev, id, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetModelCredentials(ctx, rev, id, "token", "", "test"); !errors.Is(err, ErrNotFound) {
		t.Fatal("expected deleted profile rejection", err)
	}
}
