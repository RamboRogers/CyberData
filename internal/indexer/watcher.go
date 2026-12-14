// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/policy"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
	"github.com/fsnotify/fsnotify"
)

const (
	maxDirectoryWatches = 1500
	maxWatchPaths       = 4096
	watchQuietPeriod    = 2 * time.Second
	maxWatchDelay       = 10 * time.Second
)

// WatchStatus counts eligible directories, not files. An incomplete walk
// cannot establish full coverage even if all known directories are watched.
type WatchStatus = store.WatchStatus

func (e *Engine) WatchStatus(rootID string) WatchStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, ok := e.watchStatus[rootID]
	if !ok {
		s = e.watchStatus[""]
	}
	if s.State == "" {
		s.State = "starting"
	}
	s.Checking = e.activeScans[rootID] != nil
	return s
}

type watchPath struct{ rootID, name string }
type watchDeadline struct{ first, due time.Time }
type watchBatch map[watchPath]watchDeadline

func (b watchBatch) add(path watchPath, now time.Time) bool {
	d, ok := b[path]
	if !ok {
		if len(b) >= maxWatchPaths {
			return false
		}
		d.first = now
	}
	d.due = now.Add(watchQuietPeriod)
	if bound := d.first.Add(maxWatchDelay); d.due.After(bound) {
		d.due = bound
	}
	b[path] = d
	return true
}

func (b watchBatch) ready(now time.Time) map[string][]string {
	paths := make(map[string][]string)
	for path, d := range b {
		if !d.due.After(now) {
			paths[path.rootID] = append(paths[path.rootID], path.name)
			delete(b, path)
		}
	}
	return paths
}

func (e *Engine) watchLoop(ctx context.Context) {
	for ctx.Err() == nil {
		w, err := fsnotify.NewWatcher()
		if err == nil {
			e.watchEvents(ctx, w)
			_ = w.Close()
		}
		e.mu.Lock()
		e.watchedDirs = map[string]string{}
		e.watchStatus = map[string]WatchStatus{"": {State: "unavailable"}}
		e.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			e.queueRecovery("")
		}
		e.Logger.Warn("live monitoring unavailable; periodic checks remain enabled", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

// The Windows backend handles Add and Remove on the same thread that
// delivers events and errors. Keep draining both channels while the watch
// list changes, then resolve queued paths against the new registrations.
func waitForWatches(w *fsnotify.Watcher, ready <-chan map[string]string) (map[string]string, []fsnotify.Event, bool) {
	events, errs := w.Events, w.Errors
	var pending []fsnotify.Event
	var lost bool
	for {
		select {
		case dirs := <-ready:
			return dirs, pending, lost
		case ev, ok := <-events:
			if !ok {
				events = nil
			} else if len(pending) < maxWatchPaths {
				pending = append(pending, ev)
			} else {
				lost = true
			}
		case _, ok := <-errs:
			if !ok {
				errs = nil
			} else {
				lost = true
			}
		}
	}
}

func (e *Engine) watchEvents(ctx context.Context, w *fsnotify.Watcher) {
	var dirs map[string]string
	batch := make(watchBatch)
	var flush, recovery <-chan time.Time
	var nextRecovery time.Time
	var lostRoot string

	// A dropped event has no safe path to check. Merge losses for two
	// seconds and rate-limit repeated overflow to one recovery per minute.
	lost := func(rootID string) {
		if recovery == nil {
			lostRoot = rootID
			recovery = time.After(max(watchQuietPeriod, time.Until(nextRecovery)))
		} else if lostRoot != rootID {
			lostRoot = ""
		}
	}

	record := func(ev fsnotify.Event) {
		rootID := dirs[ev.Name]
		if rootID == "" {
			rootID = dirs[filepath.Dir(ev.Name)]
		} else if ev.Op&(fsnotify.Create|fsnotify.Remove|fsnotify.Rename) == 0 {
			// A directory write can accompany a child event. Walking the
			// parent would turn an ordinary save into a subtree scan.
			return
		}
		if rootID == "" {
			return
		}
		if !batch.add(watchPath{rootID, ev.Name}, time.Now()) {
			lost(rootID)
		}
		if flush == nil {
			flush = time.After(watchQuietPeriod)
		}
	}

	e.ReloadWatches()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.watchReload:
			var pending []fsnotify.Event
			var overflow bool
			if runtime.GOOS == "windows" {
				ready := make(chan map[string]string)
				go func() { ready <- e.refreshWatches(ctx, w, maxDirectoryWatches) }()
				dirs, pending, overflow = waitForWatches(w, ready)
			} else {
				dirs = e.refreshWatches(ctx, w, maxDirectoryWatches)
			}
			if len(dirs) == 0 {
				clear(batch)
				flush, recovery = nil, nil
				continue
			}
			if overflow {
				lost("")
			}
			for _, ev := range pending {
				record(ev)
			}
		case ev, ok := <-w.Events:
			if !ok {
				return
			}
			record(ev)
		case <-flush:
			flush = nil
			for id, paths := range batch.ready(time.Now()) {
				e.queuePaths(id, paths)
			}
			if len(batch) != 0 {
				flush = time.After(200 * time.Millisecond)
			}
		case _, ok := <-w.Errors:
			if !ok {
				return
			}
			lost("")
		case <-recovery:
			recovery = nil
			nextRecovery = time.Now().Add(time.Minute)
			e.Logger.Warn("live notifications lost; reconciling affected folders")
			e.queueRecovery(lostRoot)
		}
	}
}

// refreshWatches keeps unchanged registrations active across scans. Count
// beyond the watch limit, but bound the list waiting for a registration.
func (e *Engine) refreshWatches(ctx context.Context, w *fsnotify.Watcher, limit int) map[string]string {
	dirs := make(map[string]string)
	status := make(map[string]WatchStatus)
	old := make(map[string]bool)
	for _, dir := range w.WatchList() {
		old[dir] = true
	}
	var add []watchPath
	settings, err := e.Store.GetSettings(ctx)
	roots, rootErr := e.Store.ListRoots(ctx, false)
	if err != nil || rootErr != nil || settings.IndexingPaused {
		roots = nil
		status[""] = WatchStatus{State: "unavailable"}
	}
	for _, r := range roots {
		if !r.Enabled || r.RemovalPending || r.Health == "unknown" || r.Health == "offline" {
			continue
		}
		if r.MountIdentity != "" {
			info, err := policy.StatRoot(r.AbsolutePath)
			if err != nil {
				status[r.RootID] = WatchStatus{State: "unavailable"}
				continue
			}
			if id, err := policy.MountIdentity(r.AbsolutePath, info); err != nil || id != r.MountIdentity {
				status[r.RootID] = WatchStatus{State: "unavailable"}
				continue
			}
		}
		exclusions, err := e.Store.ExclusionPaths(ctx, r.RootID)
		if err != nil {
			status[r.RootID] = WatchStatus{State: "unavailable"}
			continue
		}
		s := WatchStatus{State: "live"}
		_ = filepath.WalkDir(r.AbsolutePath, func(path string, d fs.DirEntry, walkErr error) error {
			if ctx.Err() != nil {
				return filepath.SkipAll
			}
			if walkErr != nil {
				s.State = "partial"
				return nil
			}
			if !d.IsDir() {
				return nil
			}
			if policy.SkipDirectory(d) {
				return filepath.SkipDir
			}
			if path != r.AbsolutePath {
				rel, err := filepath.Rel(r.AbsolutePath, path)
				if err != nil || policy.SkipDirName(d.Name()) || policy.IsExcluded(policy.NormalizeRel(rel), exclusions) {
					return filepath.SkipDir
				}
			}
			s.Total++
			if old[path] && len(dirs) < limit {
				dirs[path] = r.RootID
				delete(old, path)
			} else if len(add) < limit {
				add = append(add, watchPath{r.RootID, path})
			}
			return nil
		})
		status[r.RootID] = s
	}
	for dir := range old {
		_ = w.Remove(dir)
	}
	for _, path := range add {
		if len(dirs) >= limit || ctx.Err() != nil {
			break
		}
		// The directory may have been replaced during enumeration. Never
		// hand a replacement symlink to a backend that follows links.
		if info, err := os.Lstat(path.name); err != nil || !info.IsDir() || policy.IsLinkOrPlaceholder(info) {
			continue
		}
		if err := w.Add(path.name); err == nil {
			dirs[path.name] = path.rootID
		} else {
			// Backends such as kqueue can fail midway through registration.
			_ = w.Remove(path.name)
		}
	}
	for _, id := range dirs {
		s := status[id]
		s.Watched++
		status[id] = s
	}
	for id, s := range status {
		if s.Watched == 0 {
			s.State = "unavailable"
		} else if s.Watched < s.Total {
			s.State = "partial"
		}
		status[id] = s
	}
	e.mu.Lock()
	e.watchedDirs, e.watchStatus = dirs, status
	e.mu.Unlock()
	return dirs
}
