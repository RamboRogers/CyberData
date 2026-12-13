// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

func addWatchTestLink(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		// Directory junctions do not require Developer Mode or symlink privileges.
		if out, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/j", link, target).CombinedOutput(); err != nil {
			t.Fatalf("create junction: %v (%s)", err, out)
		}
		return
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestWatchReloadDrainsEventsAndErrors(t *testing.T) {
	for _, tc := range []struct {
		count int
		err   bool
	}{
		{1, false}, {1, true}, {maxWatchPaths + 1, false},
	} {
		w := &fsnotify.Watcher{Events: make(chan fsnotify.Event), Errors: make(chan error)}
		ready := make(chan map[string]string)
		// The backend must deliver pending notifications before Add can finish.
		go func() {
			for i := range tc.count {
				w.Events <- fsnotify.Event{Name: fmt.Sprint(i), Op: fsnotify.Write}
			}
			if tc.err {
				w.Errors <- fsnotify.ErrEventOverflow
			}
			ready <- map[string]string{"dir": "root"}
		}()
		dirs, events, lost := waitForWatches(w, ready)
		if dirs["dir"] != "root" || len(events) != min(tc.count, maxWatchPaths) ||
			events[0].Name != "0" || lost != (tc.err || tc.count > maxWatchPaths) {
			t.Fatalf("reload %+v: dirs %v events %d lost %v", tc, dirs, len(events), lost)
		}
	}
}

func TestWatchBatchDebouncesPathsIndependently(t *testing.T) {
	start := time.Unix(100, 0)
	batch := make(watchBatch)
	hot := watchPath{"r", "/root/busy.txt"}
	quiet := watchPath{"r", "/root/quiet.txt"}
	other := watchPath{"s", "/other/file.txt"}
	for _, p := range []watchPath{hot, quiet, other, quiet} {
		batch.add(p, start)
	}
	batch.add(hot, start.Add(time.Second))
	if got := batch.ready(start.Add(watchQuietPeriod - time.Millisecond)); len(got) != 0 {
		t.Fatalf("flushed before writes settled: %v", got)
	}
	got := batch.ready(start.Add(watchQuietPeriod))
	if len(got) != 2 || len(got["r"]) != 1 || got["r"][0] != quiet.name ||
		len(got["s"]) != 1 || got["s"][0] != other.name {
		t.Fatalf("unrelated writes held or duplicate paths sent: %v", got)
	}
	for elapsed := 2 * time.Second; elapsed < maxWatchDelay; elapsed += time.Second {
		batch.add(hot, start.Add(elapsed))
	}
	got = batch.ready(start.Add(maxWatchDelay))
	if len(got["r"]) != 1 || got["r"][0] != hot.name || len(batch) != 0 {
		t.Fatalf("sustained writes starved the batch: %v", got)
	}
	for i := range maxWatchPaths {
		if !batch.add(watchPath{"r", fmt.Sprint(i)}, start) {
			t.Fatal("unexpected overflow")
		}
	}
	if batch.add(hot, start) || !batch.add(watchPath{"r", "0"}, start) || len(batch) != maxWatchPaths {
		t.Fatal("overflow must signal recovery while retaining existing events")
	}
}

func TestWatchCoverageAndReload(t *testing.T) {
	e, root := testEngine(t)
	ctx := t.Context()
	_, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	e.activeScans["r"] = cancel
	if got := e.WatchStatus("r"); got.State != "starting" || !got.Checking {
		t.Fatalf("reported coverage before registration: %+v", got)
	}
	delete(e.activeScans, "r")
	w, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	for _, sub := range []string{"a", "b", "private/secret", ".git/sub"} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0700); err != nil {
			t.Fatal(err)
		}
	}
	addWatchTestLink(t, t.TempDir(), filepath.Join(root, "outside"))
	if _, err := e.Store.AddExclusion(ctx, "r", "private", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.AddRoot(ctx, "s", t.TempDir(), "second", "", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.AddRoot(ctx, "t", t.TempDir(), "changed mount", "dev:gone", "test"); err != nil {
		t.Fatal(err)
	}

	dirs := e.refreshWatches(ctx, w, 2)
	if got := e.WatchStatus("t"); got != (WatchStatus{State: "unavailable"}) {
		t.Fatalf("watched a different mount: %+v", got)
	}
	if got := e.WatchStatus("r"); got != (WatchStatus{State: "partial", Watched: 2, Total: 3}) ||
		len(dirs) != 2 || dirs[root] != "r" || dirs[filepath.Join(root, "a")] != "r" {
		t.Fatalf("wrong directory count or registration: %+v, %v", got, dirs)
	}
	if got := e.WatchStatus("s"); got != (WatchStatus{State: "unavailable", Total: 1}) {
		t.Fatalf("skipped folder missing from coverage: %+v", got)
	}
	if _, err := e.Store.AddExclusion(ctx, "r", "a", "test"); err != nil {
		t.Fatal(err)
	}
	dirs = e.refreshWatches(ctx, w, 3)
	if got := e.WatchStatus("r"); got != (WatchStatus{State: "live", Watched: 2, Total: 2}) ||
		len(w.WatchList()) != 3 || dirs[filepath.Join(root, "a")] != "" || dirs[filepath.Join(root, "b")] != "r" {
		t.Fatalf("excluded registration not replaced: %+v, %v", got, dirs)
	}
	if got := e.WatchStatus("s"); got != (WatchStatus{State: "live", Watched: 1, Total: 1}) {
		t.Fatalf("capacity not reclaimed: %+v", got)
	}
	if err := e.Store.SetIndexingPaused(ctx, true, "test"); err != nil {
		t.Fatal(err)
	}
	e.refreshWatches(ctx, w, 3)
	if len(w.WatchList()) != 0 || e.WatchStatus("r").Watched != 0 {
		t.Fatal("paused folder still watched")
	}
}

func TestLiveWriteIndexesOnlyChangedPath(t *testing.T) {
	e, root := testEngine(t)
	ctx, cancel := context.WithCancel(t.Context())
	e.background.Go(func() { e.watchLoop(ctx) })
	e.background.Go(func() { e.scanLoop(ctx) })
	defer func() { cancel(); e.Wait(3 * time.Second) }()
	wait := func(label string, ready func() bool) {
		t.Helper()
		deadline := time.Now().Add(6 * time.Second)
		for !ready() {
			if time.Now().After(deadline) {
				t.Fatalf("%s timed out, coverage %+v", label, e.WatchStatus("r"))
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	wait("watch registration", func() bool { return e.WatchStatus("r").State == "live" })
	for _, content := range []string{"first", "second"} {
		if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	wait("filename inventory", func() bool {
		files, err := e.Store.ListFilesInRoot(ctx, "r")
		return err == nil && len(files) == 1 && files[0].Filename == "note.txt" &&
			files[0].SizeBytes == 6 && files[0].FileRevision == 1 && e.ActiveScans() == 0
	})
	if r, err := e.Store.GetRoot(ctx, "r"); err != nil || r.LastCompleteScanAt != nil {
		t.Fatalf("ordinary save triggered a full scan: %+v, %v", r, err)
	}
}
