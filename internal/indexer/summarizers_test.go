// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/extract"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func addSummarizer(t *testing.T, e *Engine, name, server, placement string, vision, content bool) int64 {
	t.Helper()
	p := store.ModelProfile{Role: "summarizer", ProfileID: name, ModelID: name, Adapter: "openai_chat", Approved: true, Endpoint: server + "/" + name}
	if vision {
		p.Options = map[string]any{"modalities": []string{"text", "image"}}
	}
	saved, err := e.Store.AddModelProfile(t.Context(), 0, p, placement, "test")
	if err != nil {
		t.Fatal(err)
	}
	if content {
		if err := e.Store.SetRootModelGrant(t.Context(), "r", saved.ProfileRowID, "selected_content", "test"); err != nil {
			t.Fatal(err)
		}
	}
	return saved.ProfileRowID
}

func nextPreview(t *testing.T, e *Engine) store.IndexJob {
	t.Helper()
	jobs, err := e.Store.LeaseJobs(t.Context(), "refresh_file", 1, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("expected a preview job, got %+v (%v)", jobs, err)
	}
	return jobs[0]
}

func TestSummarizerFallbackAfterLocalIndexing(t *testing.T) {
	ctx := t.Context()
	e, dir := testEngine(t)
	f := addFile(t, e, dir, "file.txt", "approved content")
	e.curate(ctx, "r", nil)
	e.processRefreshFile(ctx, nextPreview(t, e))
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) != 2 {
			t.Error("invalid request")
			return
		}
		prompt := body.Messages[1].Content
		switch calls.Add(1) {
		case 1:
			if r.URL.Path != "/primary" {
				t.Error("primary not first")
			}
			w.WriteHeader(503)
		case 2:
			if r.URL.Path != "/names" || strings.Contains(prompt, "approved content") {
				t.Error("wrong curator or disclosed content")
			}
			var input struct{ Groups []folderGroup }
			if err := json.Unmarshal([]byte(prompt), &input); err != nil || len(input.Groups) != 1 {
				t.Error("missing group")
				return
			}
			fmt.Fprintf(w, `{"choices":[{"message":{"content":"{\"recommendations\":[{\"group_id\":\"%s\",\"action\":\"label_selected\"}]}"}}]}`, input.Groups[0].GroupID)
		case 3:
			if r.URL.Path != "/offline" {
				t.Error("expected first content-enabled route")
			}
			w.WriteHeader(503)
		case 4:
			if r.URL.Path != "/backup" || !strings.Contains(prompt, "approved content") {
				t.Error("wrong summary destination or missing sample")
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"summary\":\"success\"}"}}]}`)
		default:
			t.Error("unexpected model call")
		}
	}))
	defer server.Close()
	primary := addSummarizer(t, e, "primary", server.URL, "primary", false, false)
	names := addSummarizer(t, e, "names", server.URL, "fallback", false, false)
	addSummarizer(t, e, "offline", server.URL, "fallback", false, true)
	backup := addSummarizer(t, e, "backup", server.URL, "fallback", false, true)
	e.curate(ctx, "r", nil)
	plans, err := e.Store.ListCurationPlans(ctx, "r")
	if err != nil || len(plans) != 1 || plans[0].ProfileRowID != names || plans[0].Action != "label_selected" {
		t.Fatal("wrong plan", plans, err)
	}
	job := nextPreview(t, e)
	if job.PipelineKey != fmt.Sprintf("portable-v1:p%d:label", primary) {
		t.Fatal("unexpected job", job)
	}
	e.processRefreshFile(ctx, job)
	sum, err := e.Store.GetSummaryByRowID(ctx, f.FileRowID, f.FileRevision)
	if err != nil || sum.ProfileRowID != backup || sum.ContentSummary != "success" {
		t.Fatal(sum, err)
	}
	e.curate(ctx, "r", nil)
	if q, err := e.Store.GetQueueStats(ctx); err != nil || q.Queued != 0 || calls.Load() != 4 {
		t.Fatal(q, err, calls.Load())
	}
}

func TestSummaryPermissionRevokedDuringPrimary(t *testing.T) {
	ctx := t.Context()
	e, dir := testEngine(t)
	f := addFile(t, e, dir, "file.txt", "secret")
	var backup atomic.Int64
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/primary" {
			t.Error("revoked backup received a preview")
		}
		if err := e.Store.SetRootModelGrant(ctx, "r", backup.Load(), "names_metadata", "test"); err != nil {
			t.Error(err)
		}
		w.WriteHeader(503)
	}))
	defer server.Close()
	primary := addSummarizer(t, e, "primary", server.URL, "primary", false, true)
	backup.Store(addSummarizer(t, e, "backup", server.URL, "fallback", false, true))
	if err := e.Store.EnqueueJob(ctx, f.FileRowID, f.FileRevision, "refresh_file", fmt.Sprintf("label_selected:p%d", primary)); err != nil {
		t.Fatal(err)
	}
	e.processRefreshFile(ctx, nextPreview(t, e))
	if calls.Load() != 1 {
		t.Fatalf("sent %d requests", calls.Load())
	}
}

func TestVisionFallbackRetriesWholeDocument(t *testing.T) {
	ctx := t.Context()
	e, dir := testEngine(t)
	ref := addFile(t, e, dir, "scan.pdf", "document")
	f, err := e.Store.GetFileByID(ctx, ref.FileID)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if (n <= 2 && r.URL.Path != "/first") || (n > 2 && r.URL.Path != "/second") {
			t.Errorf("unexpected call %d to %s", n, r.URL.Path)
		}
		if n == 2 {
			w.WriteHeader(503)
			return
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":"{\"summary\":\"Test\"}\n---TRANSCRIPT---\n%s"}}]}`, r.URL.Path)
	}))
	defer server.Close()
	primary := addSummarizer(t, e, "text", server.URL, "primary", false, true)
	addSummarizer(t, e, "blocked", server.URL, "fallback", true, false)
	first := addSummarizer(t, e, "first", server.URL, "fallback", true, true)
	second := addSummarizer(t, e, "second", server.URL, "fallback", true, true)
	if p, v, err := e.Store.PreviewRoute(ctx, "r"); err != nil || p != primary || v != first {
		t.Fatal(p, v, err)
	}
	if route := e.pageProfiles(ctx, f, "extract_titles:manual"); len(route.profiles) != 0 {
		t.Fatal("local job allowed vision")
	}
	if route := e.pageProfiles(ctx, f, fmt.Sprintf("pdf_vlm:p%d", first)); len(route.profiles) != 0 {
		t.Fatal("stale primary allowed vision")
	}
	if err := e.Store.SaveSampleAndFacts(ctx, f.FileRowID, f.FileRevision, store.SampleRecord{Method: "pdf_ocr", SampleHash: "old", ExtractorVersion: "test"}, nil, "ready"); err != nil {
		t.Fatal(err)
	}
	if n, err := e.Store.QueueVLMRefresh(ctx, primary); err != nil || n != 1 {
		t.Fatal("expected one upgrade", n, err)
	}
	j := nextPreview(t, e)
	original := &extract.Result{PDF: &extract.PDFDocument{Total: 2, Pages: []extract.PDFPage{
		{Number: 1, Method: "scan", Image: []byte("1")}, {Number: 2, Method: "scan", Image: []byte("2")},
	}}}
	route := e.pageProfiles(ctx, f, j.PipelineKey)
	sample, summary, code, err := e.analyzeScans(ctx, j, f, dir, route, original, extract.Budget{})
	if err != nil || code != "" || calls.Load() != 4 || summary.ProfileRowID != second || strings.Count(sample.Text, "/second") != 2 || strings.Contains(sample.Text, "/first") {
		t.Fatalf("mixed results %+v %+v %q, calls=%d", sample, summary, code, calls.Load())
	}
	if !e.modelCoolingDown(first) || e.modelCoolingDown(second) {
		t.Fatal("vision provider health does not reflect outage")
	}
	rec := store.SampleRecord{Method: sample.Method, SampleText: sample.Text, SampleHash: sample.SampleHash, ExtractorVersion: "test"}
	if err := e.Store.SaveJobPreview(ctx, j, f.FileID, rec, sample.Facts, "ready", summary); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.SetModelChain(ctx, 0, "summarizer", []int64{primary, first}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.SaveJobPreview(ctx, j, f.FileID, rec, sample.Facts, "ready", summary); err != store.ErrRevisionConflict {
		t.Fatal("inactive route allowed", err)
	}
}

func TestVisionGrantUpgradesPreviouslySampledImageOnce(t *testing.T) {
	ctx := t.Context()
	e, dir := testEngine(t)
	ref := addFile(t, e, dir, "image.jpg", "fixture")
	f, err := e.Store.GetFileByID(ctx, ref.FileID)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/vision" {
			t.Error("preview sent to text model")
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"summary\":\"image\"}"}}]}`)
	}))
	defer server.Close()
	primary := addSummarizer(t, e, "text", server.URL, "primary", false, true)
	vision := addSummarizer(t, e, "vision", server.URL, "fallback", true, false)
	queue := func(want int) {
		t.Helper()
		if n, err := e.Store.QueueMissingPreviews(ctx, "r", nil); err != nil || n != want {
			t.Fatalf("queued %d, want %d: %v", n, want, err)
		}
	}
	queue(1)
	j := nextPreview(t, e)
	if err := e.Store.SaveJobPreview(ctx, j, f.FileID, store.SampleRecord{Method: "image_preview", SampleHash: "x", ExtractorVersion: "test"}, nil, "ready", nil); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.CompleteJob(ctx, j.JobID, j.LeaseToken); err != nil {
		t.Fatal(err)
	}
	queue(0)
	if err := e.Store.SetActiveGrants(ctx, "r", vision, true, "test"); err != nil {
		t.Fatal(err)
	}
	queue(1)
	update := nextPreview(t, e)
	if update.PipelineKey != fmt.Sprintf("portable-v1:p%d:vision", primary) {
		t.Fatal(update)
	}
	if err := e.enrichSample(ctx, f, &extract.Result{Method: "image_preview", SampleHash: "x", ImageJPEG: []byte("fixture")}, update); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.CompleteJob(ctx, update.JobID, update.LeaseToken); err != nil {
		t.Fatal(err)
	}
	queue(0)
	if sum, err := e.Store.GetSummaryByRowID(ctx, f.FileRowID, f.FileRevision); err != nil || sum.ProfileRowID != vision || calls.Load() != 1 {
		t.Fatal(sum, err, calls.Load())
	}
}
