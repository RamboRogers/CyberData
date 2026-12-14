// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestReplacementGenerationAndChangedSummary(t *testing.T) {
	e, dir := testEngine(t)
	ctx := t.Context()
	prev := activate(t, e, "embeddings", "nemotron_v2", "http://example.invalid")
	g, err := e.Store.EnsureEmbeddingGeneration(ctx, prev.ProfileRowID, "original", 2, filenameRecipe, summaryRecipe, queryRecipe)
	if err != nil {
		t.Fatal(err)
	}
	f := addFile(t, e, dir, "scope.txt", "local")
	chat := activate(t, e, "summarizer", "openai_chat", "http://example.invalid")
	if err := e.Store.SaveSampleAndFacts(ctx, f.FileRowID, 1, store.SampleRecord{Method: "text", SampleHash: "sample", ExtractorVersion: "test"}, nil, "ready"); err != nil {
		t.Fatal(err)
	}
	save := func(text string) {
		t.Helper()
		err := e.Store.SaveSummary(ctx, store.SummaryRecord{
			FileRowID: f.FileRowID, FileRevision: 1, ProfileRowID: chat.ProfileRowID,
			SummaryPromptVersion: "v1", SummaryInputHash: text, ContentSummary: text,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	save("first version")
	received := make(chan string, 8)
	release := make(chan struct{})
	var probes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Texts     []string `json:"texts"`
			InputType string   `json:"input_type"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Texts) != 1 {
			t.Errorf("embedding input: %+v, %v", body, err)
			return
		}
		if body.InputType == "query" {
			probes.Add(1)
		} else {
			received <- body.Texts[0]
			if body.Texts[0] == "first version" {
				<-release
			}
		}
		fmt.Fprint(w, `{"embeddings":{"float":[[1,0,0]]}}`)
	}))
	t.Cleanup(server.Close)
	next := activate(t, e, "embeddings", "nemotron_v2", server.URL)
	runWorkers(t, e)
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	wantText := func(text string) {
		t.Helper()
		select {
		case got := <-received:
			if got != text {
				t.Fatalf("wrong input %q, expected %q", got, text)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %q", text)
		}
	}
	wantText(store.FilenameEmbeddingInput("scope.txt", "scope.txt"))
	wantText("first version")
	if serving, err := e.Store.GetServingGeneration(ctx); err != nil || serving == nil || serving.GenerationID != g.GenerationID {
		t.Fatalf("partial replacement became searchable: %+v, %v", serving, err)
	}
	save("second version")
	unblock()
	e.WakeWorkers()
	wantText("second version")
	waitForQueue(t, e, func(q store.QueueStats) bool {
		serving, _ := e.Store.GetServingGeneration(ctx)
		return serving != nil && serving.ProfileRowID == next.ProfileRowID && q.Done == 2
	})
	save("third version")
	e.WakeWorkers()
	wantText("third version")
	waitForQueue(t, e, func(q store.QueueStats) bool { return q.Done == 2 })
	if probes.Load() != 1 {
		t.Fatalf("replacement probed %d times", probes.Load())
	}
}

func TestOfflineReplacementDoesNotUseServingGeneration(t *testing.T) {
	e, dir := testEngine(t)
	ctx := t.Context()
	prev := activate(t, e, "embeddings", "nemotron_v2", "http://example.invalid")
	g, err := e.Store.EnsureEmbeddingGeneration(ctx, prev.ProfileRowID, "original", 2, filenameRecipe, summaryRecipe, queryRecipe)
	if err != nil {
		t.Fatal(err)
	}
	f := addFile(t, e, dir, "safety.txt", "local")
	if err := e.Store.EnqueueJob(ctx, f.FileRowID, 1, "embed_filename", fmt.Sprintf("gen:%d", g.GenerationID)); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	next := activate(t, e, "embeddings", "nemotron_v2", server.URL)
	runWorkers(t, e)
	waitForQueue(t, e, func(q store.QueueStats) bool {
		h, ok := e.Models.GetHealth(next.ProfileRowID)
		return ok && h.Status == "offline"
	})
	for range 5 {
		e.WakeWorkers()
		time.Sleep(10 * time.Millisecond)
	}
	if calls.Load() != 1 {
		t.Fatalf("outage caused %d provider requests", calls.Load())
	}
	if serving, err := e.Store.GetServingGeneration(ctx); err != nil || serving == nil || serving.GenerationID != g.GenerationID {
		t.Fatalf("outage replaced serving generation: %+v, %v", serving, err)
	}
	if q, err := e.Store.GetQueueStats(ctx); err != nil || q.Queued+q.Leased+q.Dead != 0 {
		t.Fatalf("inactive generation jobs must be dormant: %+v, %v", q, err)
	}
}

func TestEmbeddingFallbacksBackfillIndependently(t *testing.T) {
	e, dir := testEngine(t)
	ctx := t.Context()
	f := addFile(t, e, dir, "file.txt", "preview")
	if err := e.Store.SaveSampleAndFacts(ctx, f.FileRowID, 1, store.SampleRecord{Method: "text", SampleHash: "hash", ExtractorVersion: "test"}, nil, "ready"); err != nil {
		t.Fatal(err)
	}
	chat := activate(t, e, "summarizer", "openai_chat", "http://example.invalid")
	if err := e.Store.SaveSummary(ctx, store.SummaryRecord{FileRowID: f.FileRowID, FileRevision: 1, ProfileRowID: chat.ProfileRowID, SummaryPromptVersion: "version", SummaryInputHash: "hash", ContentSummary: "private summary"}); err != nil {
		t.Fatal(err)
	}
	var summaries atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Model string
			Texts []string
			Type  string `json:"input_type"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input.Texts) != 1 {
			t.Error("bad request", input, err)
			return
		}
		if input.Model == "offline" {
			w.WriteHeader(503)
			return
		}
		if input.Type == "document" && input.Texts[0] == "private summary" {
			if input.Model != "permitted" {
				t.Error("summary sent to names-only model", input.Model)
			}
			summaries.Add(1)
		}
		fmt.Fprint(w, `{"embeddings":{"float":[[0,1]]}}`)
	}))
	t.Cleanup(server.Close)
	var ids []int64
	// More models than embedding slots. Failure to probe the primary must
	// neither block later indexes nor enroll the inactive saved profile.
	for i, name := range []string{"offline", "one", "two", "three", "permitted", "saved"} {
		placement := "fallback"
		if i == 0 {
			placement = "primary"
		} else if name == "saved" {
			placement = "saved"
		}
		p, err := e.Store.AddModelProfile(ctx, 0, store.ModelProfile{Role: "embeddings", Adapter: "nemotron_v2", ProfileID: name, ModelID: name, Approved: true, Endpoint: server.URL}, placement, "test")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, p.ProfileRowID)
		if name == "permitted" {
			if err := e.Store.SetActiveGrants(ctx, "r", p.ProfileRowID, true, "test"); err != nil {
				t.Fatal(err)
			}
		}
	}
	runWorkers(t, e)
	waitForQueue(t, e, func(q store.QueueStats) bool {
		ready, _ := e.Store.ReadyEmbeddings(ctx)
		return len(ready) == 4 && q.Done == 5 && q.Queued+q.Leased == 0
	})
	g, err := e.Store.ActiveGeneration(ctx)
	if err != nil || g == nil || g.ProfileRowID != ids[1] || summaries.Load() != 1 {
		t.Fatal("wrong fallback or grant", g, summaries.Load(), err)
	}
	if _, ok := e.Models.GetHealth(ids[5]); ok {
		t.Fatal("inactive model was probed")
	}
	if _, err := e.Store.SetModelChain(ctx, 0, "embeddings", nil, "test"); err != nil {
		t.Fatal(err)
	}
	if q, err := e.Store.GetQueueStats(ctx); err != nil || q.Done+q.Queued+q.Dead+q.Leased != 0 {
		t.Fatalf("disabled indexes still counted: %+v %v", q, err)
	}
	if _, err := e.Store.EnsureEmbeddingGeneration(ctx, ids[0], "stale", 2, filenameRecipe, summaryRecipe, queryRecipe); err != store.ErrRevisionConflict {
		t.Fatal("late synthetic probe reactivated disabled role", err)
	}
}
