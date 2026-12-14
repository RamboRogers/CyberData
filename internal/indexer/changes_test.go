// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func watchNow(t *testing.T, e *Engine, paths ...string) {
	t.Helper()
	e.queuePaths("r", paths)
	// Simulate the scan loop's dispatch, with no other goroutines active.
	delete(e.pendingScans, "r")
	if err := e.ScanRoot(t.Context(), "r", "watch"); err != nil {
		t.Fatal(err)
	}
}

func TestPeriodicFindsMissedChangesWithoutRewritingUnchangedRows(t *testing.T) {
	e, dir := testEngine(t)
	ctx := t.Context()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files := func() map[string]store.FileRecord {
		t.Helper()
		list, err := e.Store.ListFilesInRoot(ctx, "r")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]store.FileRecord{}
		for _, f := range list {
			out[f.RelativePath] = f
		}
		return out
	}
	for _, name := range []string{"edited.txt", "untouched.txt", "removed.txt", "empty.txt"} {
		write(name, "original")
	}
	if err := e.ScanRoot(ctx, "r", "manual"); err != nil {
		t.Fatal(err)
	}
	old := files()
	full, err := e.Store.LatestScanRun(ctx, "r")
	if err != nil || full == nil {
		t.Fatal(err)
	}
	before, err := e.Store.ListChecks(ctx, time.Now())
	if err != nil || before["r"].NextCheckAt == nil {
		t.Fatal("missing default check", err)
	}
	if err := e.Store.DeleteSchedule(ctx, "daily", "test"); err != nil {
		t.Fatal(err)
	}
	write("edited.txt", "changed now")
	write("empty.txt", "")
	write("new.txt", "first change")
	if err := os.Remove(filepath.Join(dir, "removed.txt")); err != nil {
		t.Fatal(err)
	}
	due := time.UnixMilli(*before["r"].NextCheckAt)
	e.checkSchedules(ctx, due.Add(-time.Millisecond))
	e.Wait(3 * time.Second)
	if got := files(); got["edited.txt"].FileRevision != 1 || len(got) != 4 {
		t.Fatal("ran too early", got)
	}
	e.checkSchedules(ctx, due)
	e.Wait(3 * time.Second)
	got := files()
	if len(got) != 3 || got["new.txt"].FileRevision != 1 || got["edited.txt"].FileRevision != 2 ||
		got["untouched.txt"].LastSeenAt != old["untouched.txt"].LastSeenAt || got["untouched.txt"].FileRevision != 1 {
		t.Fatalf("missing change or unnecessary writes: %+v", got)
	}
	after, err := e.Store.ListChecks(ctx, time.Now())
	if err != nil || *after["r"].LastCheckedAt <= *before["r"].LastCheckedAt {
		t.Fatal("no successful check recorded", err)
	}
	last, _ := e.Store.LatestScanRun(ctx, "r")
	if last.ScanID != full.ScanID {
		t.Fatalf("periodic check counted as a full scan: %+v", last)
	}
	if q, err := e.Store.GetQueueStats(ctx); err != nil || q.Queued != 3 {
		t.Fatalf("preview work: %+v %v", q, err)
	}
}

func TestWatcherScopedWritesMovesAndSafety(t *testing.T) {
	e, dir := testEngine(t)
	ctx := t.Context()
	for _, name := range []string{"private", ".git", "A%_1", "AB_1"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.Store.AddExclusion(ctx, "r", "private", "test"); err != nil {
		t.Fatal(err)
	}
	write := func(base, name string) string {
		t.Helper()
		p := filepath.Join(base, name)
		if err := os.WriteFile(p, []byte("local data"), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	external := t.TempDir()
	addWatchTestLink(t, external, filepath.Join(dir, "link"))
	ignored := write(dir, "unreported.txt")
	safe := write(dir, "A%_1/letter.txt")
	watchNow(t, e, safe, safe, filepath.Join(dir, "A%_1"), write(dir, "private/hidden.txt"),
		write(dir, ".git/hidden.txt"), write(dir, "secrets.yaml"), write(external, "outside.txt"),
		filepath.Join(dir, "link/outside.txt"))
	files, err := e.Store.ListFilesInRoot(ctx, "r")
	if err != nil || len(files) != 1 || files[0].RelativePath != "A%_1/letter.txt" {
		t.Fatalf("unexpected inventory: %+v, %v", files, err)
	}
	saved := files[0]
	renamed := filepath.Join(dir, "AB_1/new.txt")
	if err := os.Rename(safe, renamed); err != nil {
		t.Fatal(err)
	}
	watchNow(t, e, safe, renamed)
	f, err := e.Store.GetFileByID(ctx, saved.FileID)
	if err != nil || f.FileRevision != 2 || f.RelativePath != "AB_1/new.txt" {
		t.Fatal("move lost identity", f, err)
	}
	if err := os.Remove(renamed); err != nil {
		t.Fatal(err)
	}
	watchNow(t, e, renamed)
	if files, err := e.Store.ListFilesInRoot(ctx, "r"); err != nil || len(files) != 0 {
		t.Fatal("missing row retained or unreported path scanned", files, err)
	}
	if _, err := os.Stat(ignored); err != nil {
		t.Fatal(err)
	}
}

func TestTemporarySavesAppearOnlyAfterRename(t *testing.T) {
	e, dir := testEngine(t)
	ctx := t.Context()
	if err := os.Mkdir(filepath.Join(dir, "draft.download"), 0700); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, name := range []string{"map.svg.part", "draft.download/file.txt", "~$agenda.docx", ".~lock.schedule.ods#", ".draft.md.swp"} {
		path := filepath.Join(dir, name)
		paths = append(paths, path)
		if err := os.WriteFile(path, []byte("<svg><text>Harbor</text></svg>"), 0600); err != nil {
			t.Fatal(err)
		}
		if out := (sampleRequest{Root: dir, RelativePath: name, Operation: "read"}).sample(); out.Code != "unsafe_file" {
			t.Fatal("opened temporary file", name, out)
		}
	}
	watchNow(t, e, paths...)
	for _, trigger := range []string{"periodic", "manual"} {
		if err := e.ScanRoot(ctx, "r", trigger); err != nil {
			t.Fatal(err)
		}
		if files, err := e.Store.ListFilesInRoot(ctx, "r"); err != nil || len(files) != 0 {
			t.Fatal("temporary inventory", files, err)
		}
		if q, err := e.Store.GetQueueStats(ctx); err != nil || q.Queued != 0 {
			t.Fatal("temporary jobs", q, err)
		}
	}
	final := filepath.Join(dir, "map.svg")
	if err := os.Rename(paths[0], final); err != nil {
		t.Fatal(err)
	}
	watchNow(t, e, paths[0], final)
	runWorkers(t, e)
	waitForQueue(t, e, func(q store.QueueStats) bool { return q.Done == 1 })
	files, err := e.Store.ListFilesInRoot(ctx, "r")
	if err != nil || len(files) != 1 || files[0].Filename != "map.svg" || files[0].FileFamily != "image" {
		t.Fatal("final inventory", files, err)
	}
	if hits, err := e.Store.SearchLexical(ctx, "Harbor", store.SearchFilter{FileFamily: "image"}, 10); err != nil || len(hits) != 1 {
		t.Fatal("finished SVG", hits, err)
	}
}

func TestCaseOnlyRenameKeepsOneFile(t *testing.T) {
	e, dir := testEngine(t)
	original := addFile(t, e, dir, "Invoice.txt", "paid")
	oldPath, newPath := filepath.Join(dir, "Invoice.txt"), filepath.Join(dir, "invoice.txt")
	if err := os.Rename(oldPath, newPath); err != nil {
		t.Fatal(err)
	}
	watchNow(t, e, newPath)
	watchNow(t, e, oldPath)
	if err := e.ScanRoot(t.Context(), "r", "manual"); err != nil {
		t.Fatal(err)
	}
	files, err := e.Store.ListFilesInRoot(t.Context(), "r")
	if err != nil || len(files) != 1 || files[0].FileID != original.FileID || files[0].RelativePath != "invoice.txt" {
		t.Fatalf("case-only rename: %+v, %v", files, err)
	}
}

func TestWatchReplacesSubtreeAndFile(t *testing.T) {
	e, dir := testEngine(t)
	p := filepath.Join(dir, "entry")
	if err := os.WriteFile(p, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	watchNow(t, e, p)
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "child.txt"), []byte("child"), 0600); err != nil {
		t.Fatal(err)
	}
	watchNow(t, e, p)
	files, err := e.Store.ListFilesInRoot(t.Context(), "r")
	if err != nil || len(files) != 1 || files[0].RelativePath != "entry/child.txt" {
		t.Fatal("old file retained", files, err)
	}
	if err := os.Rename(p, p+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	watchNow(t, e, p)
	files, err = e.Store.ListFilesInRoot(t.Context(), "r")
	if err != nil || len(files) != 1 || files[0].RelativePath != "entry" {
		t.Fatal("old subtree retained", files, err)
	}
}

func TestWatcherDoesNotBlockOnCurator(t *testing.T) {
	e, dir := testEngine(t)
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"recommendations\":[]}"}}]}`)
	}))
	defer srv.Close()
	defer func() { unblock(); cancel(); e.Wait(3 * time.Second) }()
	activate(t, e, "summarizer", "openai_chat", srv.URL)
	e.background.Go(func() { e.scanLoop(ctx) })
	for _, name := range []string{"one.txt", "two.txt"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		e.queuePaths("r", []string{p})
		if name == "one.txt" {
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("curator did not start")
			}
		}
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		if files, err := e.Store.ListFilesInRoot(ctx, "r"); err == nil && len(files) == 2 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("slow curation held up later filenames")
}

func TestPeriodicRejectsDifferentMount(t *testing.T) {
	e, _ := testEngine(t)
	ctx := t.Context()
	path := t.TempDir()
	if _, err := e.Store.AddRoot(ctx, "other", path, "Removable", "dev:unmounted", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.UpsertFileInventory(ctx, store.FileRecord{RootID: "other", RelativePath: "keep.txt", AbsolutePath: filepath.Join(path, "keep.txt"), Filename: "keep.txt", FileFamily: "text", SizeBytes: 10, StatSignature: "old"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.ScanRoot(ctx, "other", "periodic"); err == nil {
		t.Fatal("unmounted folder treated as empty")
	}
	files, err := e.Store.ListFilesInRoot(ctx, "other")
	if err != nil || len(files) != 1 {
		t.Fatal("cleared files on changed mount", err)
	}
	r, err := e.Store.GetRoot(ctx, "other")
	if err != nil || r.Health != "offline" {
		t.Fatalf("root not offline: %+v %v", r, err)
	}
}

func TestScheduledScanWinsOverDuePeriodicCheck(t *testing.T) {
	e, dir := testEngine(t)
	ctx := t.Context()
	if err := e.Store.RecordCheck(ctx, "r", time.Now().Add(-time.Hour), true, false); err != nil {
		t.Fatal(err)
	}
	rules, err := e.Store.ListSchedules(ctx)
	if err != nil || len(rules) != 1 {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	e.checkSchedules(ctx, time.UnixMilli(*rules[0].NextRunAt))
	e.Wait(3 * time.Second)
	run, err := e.Store.LatestScanRun(ctx, "r")
	if err != nil || run == nil || run.TriggerKind != "scheduled" || run.FilesChanged != 1 || run.Status != "complete" {
		t.Fatalf("scheduled walk superseded: %+v %v", run, err)
	}
}
