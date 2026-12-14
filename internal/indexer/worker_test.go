// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/policy"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func testEngine(t *testing.T) (*Engine, string) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	root, err := st.AddRoot(t.Context(), "r", t.TempDir(), "fixture", "", "test")
	if err != nil {
		t.Fatal(err)
	}
	return NewEngine(st, models.NewClient(), config.Defaults(), nil), root.AbsolutePath
}

func addFile(t *testing.T, e *Engine, dir, name, text string) store.UpsertFileResult {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := policy.FileIdentity(path, info)
	if err != nil {
		t.Fatal(err)
	}
	sig := fileSignature(id, info)
	f, err := e.Store.UpsertFileInventory(t.Context(), store.FileRecord{
		RootID: "r", RelativePath: name, AbsolutePath: path, Filename: name,
		FileFamily: "text", SizeBytes: info.Size(), ModifiedAt: info.ModTime().UnixMilli(),
		StatSignature: sig, FSIdentity: id,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func activate(t *testing.T, e *Engine, role, adapter, endpoint string) store.ModelProfile {
	t.Helper()
	ctx := t.Context()
	p, err := e.Store.UpsertModelProfile(ctx, store.ModelProfile{
		ProfileID: role, Role: role, Adapter: adapter, ModelID: "fixture", Endpoint: endpoint, Approved: true,
	}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.ActivateModelProfile(ctx, 0, role, p.ProfileRowID, "test"); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.SetRootModelGrant(ctx, "r", p.ProfileRowID, "selected_content", "test"); err != nil {
		t.Fatal(err)
	}
	return p
}

func waitForQueue(t *testing.T, e *Engine, want func(store.QueueStats) bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		q, err := e.Store.GetQueueStats(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if want(q) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("queue failed to progress: %+v", q)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func runWorkers(t *testing.T, e *Engine) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		e.workerLoop(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(3 * time.Second):
			t.Error("workers did not stop")
		}
	})
	e.WakeWorkers()
}

func TestSlowSummaryDoesNotBlockLaterFiles(t *testing.T) {
	e, dir := testEngine(t)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-release
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"summary\":\"test\"}"}}]}`)
	}))
	t.Cleanup(srv.Close)
	p := activate(t, e, "summarizer", "openai_chat", srv.URL)
	for i := range 12 {
		f := addFile(t, e, dir, fmt.Sprintf("file%d.txt", i), "local sample")
		pipe := "extract_titles:manual"
		if i == 0 {
			pipe = fmt.Sprintf("label_selected:p%d", p.ProfileRowID)
		}
		if err := e.Store.EnqueueJob(t.Context(), f.FileRowID, f.FileRevision, "refresh_file", pipe); err != nil {
			t.Fatal(err)
		}
	}
	runWorkers(t, e)
	t.Cleanup(func() { close(release) })
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("summary never started")
	}
	waitForQueue(t, e, func(q store.QueueStats) bool { return q.Done == 11 && q.Leased == 1 })
}

func TestCorruptFileIsRetryableNotSuccessful(t *testing.T) {
	e, dir := testEngine(t)
	for _, name := range []string{"broken.docx", "good.txt"} {
		f := addFile(t, e, dir, name, "not a zip")
		if err := e.Store.EnqueueJob(t.Context(), f.FileRowID, f.FileRevision, "refresh_file", "extract_titles:manual"); err != nil {
			t.Fatal(err)
		}
	}
	runWorkers(t, e)
	waitForQueue(t, e, func(q store.QueueStats) bool { return q.Queued+q.Leased == 0 })
	q, err := e.Store.GetQueueStats(t.Context())
	if err != nil || q.Done != 1 || q.Dead != 1 || q.ByError["extract_failed"] != 1 {
		t.Fatalf("expected only the broken file to fail: %+v %v", q, err)
	}
	// Keep the same revision and prove a manual retry does not touch the good job.
	if n, err := e.Store.RetryDeadJobs(t.Context()); err != nil || n != 1 {
		t.Fatalf("retry: %d %v", n, err)
	}
	e.WakeWorkers()
	waitForQueue(t, e, func(q store.QueueStats) bool { return q.Done == 1 && q.Dead == 1 })
	addFile(t, e, dir, "broken.docx", "a new revision of the document")
	q, err = e.Store.GetQueueStats(t.Context())
	if err != nil || q.Dead != 0 || len(q.ByError) != 0 {
		t.Fatalf("old failure survived revision change: %+v %v", q, err)
	}
}

func TestStuckAndCrashedExtractorsDoNotBlockHealthyFiles(t *testing.T) {
	e, dir := testEngine(t)
	for _, name := range []string{"hang.txt", "panic.txt", "a.txt", "b.txt", "c.txt", "d.txt", "e.txt", "f.txt", "g.txt"} {
		f := addFile(t, e, dir, name, "test text")
		if err := e.Store.EnqueueJob(t.Context(), f.FileRowID, f.FileRevision, "refresh_file", "extract_titles:manual"); err != nil {
			t.Fatal(err)
		}
	}
	runWorkers(t, e)
	waitForQueue(t, e, func(q store.QueueStats) bool {
		return q.Done == 7 && q.Leased == 1 && q.ByError["extract_crash"] == 1
	})
	// The helper should be killed and reaped at the normal six-second deadline.
	time.Sleep(2 * time.Second)
	waitForQueue(t, e, func(q store.QueueStats) bool {
		return q.Done == 7 && q.Dead == 2 && q.Leased == 0 && q.ByError["extract_timeout"] == 1
	})
}

func TestEmbeddingFailureIsolation(t *testing.T) {
	for _, status := range []int{400, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			e, dir := testEngine(t)
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var body struct{ Texts []string }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				var vs [][]float32
				for _, s := range body.Texts {
					if status == 503 || strings.Contains(s, "poison") {
						http.Error(w, "rejected", status)
						return
					}
					vs = append(vs, []float32{1, 0})
				}
				json.NewEncoder(w).Encode(map[string]any{"embeddings": map[string]any{"float": vs}})
			}))
			t.Cleanup(srv.Close)
			p := activate(t, e, "embeddings", "nemotron_v2", srv.URL)
			gen, err := e.Store.EnsureEmbeddingGeneration(t.Context(), p.ProfileRowID, "fixture", 2, filenameRecipe, summaryRecipe, queryRecipe)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"one.txt", "poison.txt", "two.txt"} {
				f := addFile(t, e, dir, name, "local")
				if err := e.Store.EnqueueJob(t.Context(), f.FileRowID, f.FileRevision, "embed_filename", fmt.Sprintf("gen:%d", gen.GenerationID)); err != nil {
					t.Fatal(err)
				}
			}
			runWorkers(t, e)
			waitForQueue(t, e, func(q store.QueueStats) bool { return calls.Load() > 0 && q.Leased == 0 })
			q, err := e.Store.GetQueueStats(t.Context())
			if err != nil || (status == 400 && (q.Done != 2 || q.Dead != 1)) || (status == 503 && (calls.Load() != 1 || q.Queued != 3)) {
				t.Fatalf("calls=%d queue=%+v err=%v", calls.Load(), q, err)
			}
		})
	}
}
