// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestSummarizerTimeBudgetDoesNotShrinkWithFallbacks(t *testing.T) {
	e, _ := testEngine(t)
	route := summaryRoute{profiles: []store.ModelProfile{
		{ProfileRowID: 1, Role: "summarizer"}, {ProfileRowID: 2, Role: "summarizer"}, {ProfileRowID: 3, Role: "summarizer"},
	}}
	check := func(pdf bool, want time.Duration) {
		t.Helper()
		err := e.trySummarizers(t.Context(), route, store.IndexJob{}, pdf, func(ctx context.Context, p store.ModelProfile) error {
			deadline, ok := ctx.Deadline()
			left := time.Until(deadline)
			if !ok || p.ProfileRowID != 1 || left <= want-time.Second || left > want {
				t.Fatalf("primary budget %s, expected %s", left, want)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	check(false, 120*time.Second)
	check(true, 150*time.Second)
	route.profiles[0].Options = map[string]any{"limits": map[string]any{"timeout_seconds": 20, "pdf_document_timeout_seconds": 88}}
	check(false, 20*time.Second)
	check(true, 88*time.Second)
	if modelLease < maxModelTime+55*time.Second+15*time.Second {
		t.Fatal("insufficient lease for cold extraction and commit")
	}
}

func TestMixedModelFailuresRetryOnlyEligibleDestination(t *testing.T) {
	ctx := t.Context()
	e, dir := testEngine(t)
	file := addFile(t, e, dir, "record.txt", "sample")
	var rejected, throttled atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Tokens int `json:"max_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if r.URL.Path == "/primary" {
			rejected.Add(1)
			http.Error(w, "sensitive content", 400)
			return
		}
		if req.Tokens != 640 {
			t.Errorf("unexpected summary cap %d", req.Tokens)
		}
		if throttled.Add(1) == 1 {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(429)
			return
		}
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"{\"summary\":\"OK\"}"}}]}`)
	}))
	defer srv.Close()
	primary := addSummarizer(t, e, "primary", srv.URL, "primary", false, true)
	backup := addSummarizer(t, e, "backup", srv.URL, "fallback", false, true)
	st, err := e.Store.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Store.SetModelLimits(ctx, st.ConfigRevision, backup, map[string]any{"summary_tokens": 640, "max_retries": 1}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.EnqueueJob(ctx, file.FileRowID, file.FileRevision, "refresh_file", fmt.Sprintf("label_selected:p%d", primary)); err != nil {
		t.Fatal(err)
	}
	j := nextPreview(t, e)
	e.processRefreshFile(ctx, j)
	failures, err := e.Store.ModelFailures(ctx, j.JobID)
	if err != nil || failures[primary].Code != "model_rejected" || failures[primary].RetryAt != 0 ||
		failures[backup].Code != "model_rate_limit" || failures[backup].RetryAt < store.NowMs()+110000 {
		t.Fatal("wrong destination schedule", failures, err)
	}
	if _, err := e.Store.GetSummaryByRowID(ctx, file.FileRowID, file.FileRevision); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("failure stored a summary", err)
	}
	if err := e.Store.RetryJob(ctx, j.JobID); err != nil {
		t.Fatal(err)
	}
	e.processRefreshFile(ctx, nextPreview(t, e))
	sum, err := e.Store.GetSummaryByRowID(ctx, file.FileRowID, file.FileRevision)
	if err != nil || sum.ProfileRowID != backup || sum.ContentSummary != "OK" || rejected.Load() != 1 || throttled.Load() != 2 {
		t.Fatal("incorrect retry", sum, err, rejected.Load(), throttled.Load())
	}
	history := e.Models.Diagnostics()
	if len(history) != 3 || history[0].Attempt != 2 || history[0].JobID != j.JobID || history[0].Stage != "summary" || history[2].HTTPStatus != 400 {
		t.Fatal("missing history", history)
	}
}

func TestModelBackoffAndZeroRetries(t *testing.T) {
	for i, seconds := range []int64{30, 60, 120, 240, 0} {
		now := store.NowMs()
		f := modelFailure(context.DeadlineExceeded, i+1, 4)
		if f.Code != "model_timeout" || (seconds == 0 && f.RetryAt != 0) || (seconds > 0 && (f.RetryAt < now+seconds*1000 || f.RetryAt > store.NowMs()+seconds*1000)) {
			t.Fatalf("attempt %d: %+v", i+1, f)
		}
	}
	e, dir := testEngine(t)
	ctx := t.Context()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer server.Close()
	id := addSummarizer(t, e, "only", server.URL, "primary", false, true)
	st, err := e.Store.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.SetModelLimits(ctx, st.ConfigRevision, id, map[string]any{"max_retries": 0}, "test"); err != nil {
		t.Fatal(err)
	}
	file := addFile(t, e, dir, "example.txt", "sample")
	if err := e.Store.EnqueueJob(ctx, file.FileRowID, file.FileRevision, "refresh_file", fmt.Sprintf("label_selected:p%d", id)); err != nil {
		t.Fatal(err)
	}
	e.processRefreshFile(ctx, nextPreview(t, e))
	queue, err := e.Store.GetQueueStats(ctx)
	if err != nil || queue.Dead != 1 || queue.Queued != 0 || queue.ByError["model_server"] != 1 {
		t.Fatal(queue, err)
	}
}

func TestVisionDeadlineLeavesUntriedFallbackEligible(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &Engine{Models: models.NewClient()}
		route := summaryRoute{profiles: []store.ModelProfile{{ProfileRowID: 1, Role: "summarizer"}, {ProfileRowID: 2, Role: "summarizer"}}}
		start := time.Now()
		err := e.tryRoute(t.Context(), route, nil, true, func(ctx context.Context, p store.ModelProfile) error {
			if p.ProfileRowID != 1 {
				t.Fatal("dispatched after document deadline")
			}
			<-ctx.Done()
			return ctx.Err()
		})
		var pass *routeFailure
		if !errors.As(err, &pass) || pass.retryAt != store.NowMs() || pass.failures[1].Code != "model_timeout" || len(pass.failures) != 1 || time.Since(start) != 150*time.Second {
			t.Fatalf("timed out after %s: %+v", time.Since(start), pass)
		}
		var model int64
		err = e.tryRoute(t.Context(), route, pass.failures, true, func(ctx context.Context, p store.ModelProfile) error {
			model = p.ProfileRowID
			return nil
		})
		if err != nil || model != 2 {
			t.Fatal("untried backup lost to timeout", err, model)
		}
	})
}

func TestCuratorBackoffAllowsLocalPreview(t *testing.T) {
	e, dir := testEngine(t)
	ctx := t.Context()
	addFile(t, e, dir, "sample.txt", "content")
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"recommendations\":[]}"}}]}`)
	}))
	defer srv.Close()
	id := addSummarizer(t, e, "main", srv.URL, "primary", false, true)
	plan := e.curatePass(ctx, "r", nil, curationRetries{})
	if plan.retryAt <= store.NowMs() || len(plan.batches) != 1 || calls.Load() != 1 {
		t.Fatalf("missing curator retry: %+v", plan)
	}
	q, err := e.Store.GetQueueStats(ctx)
	if err != nil || q.Queued != 1 {
		t.Fatalf("local queue blocked: %+v, %v", q, err)
	}
	plan = e.curatePass(ctx, "r", nil, plan)
	if calls.Load() != 1 || len(plan.batches) != 1 {
		t.Fatal("early retry replayed model request")
	}
	// Advance the stored wake time, as if the background timer had fired.
	for _, batch := range plan.batches {
		f := batch.failures[id]
		f.RetryAt = store.NowMs()
		batch.failures[id] = f
	}
	plan = e.curatePass(ctx, "r", nil, plan)
	if plan.retryAt != 0 || calls.Load() != 2 {
		t.Fatal("no recovery", plan, calls.Load())
	}
	events := e.Models.Diagnostics()
	if len(events) != 2 || events[0].Stage != "curator" || events[0].Attempt != 2 || events[1].HTTPStatus != 503 {
		t.Fatal(events)
	}
}
