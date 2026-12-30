// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/policy"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

type Engine struct {
	Store  *store.Store
	Models *models.Client
	Config *config.Config
	Logger *slog.Logger

	scanTrigger chan struct{}
	workerWake  chan struct{}
	cleanupWake chan struct{}
	watchReload chan struct{}

	background   sync.WaitGroup
	mu           sync.Mutex
	activeScans  map[string]context.CancelCauseFunc
	curations    map[string]*curationRun
	pendingScans map[string]string
	pendingPaths map[string]map[string]struct{}
	watchStatus  map[string]WatchStatus
	watchedDirs  map[string]string // dir -> rootID
}

func NewEngine(st *store.Store, mc *models.Client, cfg *config.Config, logger *slog.Logger) *Engine {
	if logger == nil {
		logger = slog.Default()
	}
	return &Engine{
		Store:        st,
		Models:       mc,
		Config:       cfg,
		Logger:       logger,
		scanTrigger:  make(chan struct{}, 1),
		workerWake:   make(chan struct{}, 32),
		cleanupWake:  make(chan struct{}, 32),
		watchReload:  make(chan struct{}, 1),
		activeScans:  map[string]context.CancelCauseFunc{},
		curations:    map[string]*curationRun{},
		pendingScans: map[string]string{},
		watchedDirs:  map[string]string{},
		pendingPaths: map[string]map[string]struct{}{},
		watchStatus:  map[string]WatchStatus{},
	}
}

func (e *Engine) TriggerScan(rootID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.queueScanLocked(rootID, "manual")
}

func (e *Engine) WakeWorkers() {
	select {
	case e.workerWake <- struct{}{}:
	default:
	}
}

func (e *Engine) WakeCleanup() {
	select {
	case e.cleanupWake <- struct{}{}:
	default:
	}
}

func (e *Engine) ReloadWatches() {
	select {
	case e.watchReload <- struct{}{}:
	default:
	}
}

func (e *Engine) Start(ctx context.Context) error {
	// A prior process's successful scan is not proof this process can open
	// the directory (e.g. launchd may still be awaiting Documents approval).
	if err := e.Store.PrepareForStartup(ctx); err != nil {
		return fmt.Errorf("initialize indexing queue: %w", err)
	}
	roots, err := e.Store.ListRoots(ctx, false)
	if err != nil {
		return fmt.Errorf("list roots: %w", err)
	}

	settings, err := e.Store.GetSettings(ctx)
	if err != nil {
		return err
	}
	for _, run := range []func(context.Context){e.cleanupLoop, e.scanLoop, e.watchLoop, e.scheduleLoop, e.workerLoop} {
		e.background.Go(func() { run(ctx) })
	}

	// Kick off pending cleanups & initial scans for enabled roots
	e.WakeCleanup()
	if settings.IndexingPaused {
		e.resumeIfDue(ctx)
		return nil
	}
	for _, r := range roots {
		if r.Enabled && !r.RemovalPending {
			e.startScan(ctx, r.RootID, "startup")
		}
	}
	e.ReloadWatches()
	e.WakeWorkers()
	return nil
}

// Wait allows interrupted walks to record their last progress before the
// database closes. A blocked filesystem must not prevent process shutdown.
func (e *Engine) Wait(timeout time.Duration) {
	done := make(chan struct{})
	go func() { e.background.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(timeout):
		e.Logger.Warn("indexer shutdown timed out")
	}
}

func (e *Engine) startScan(ctx context.Context, rootID, trigger string) {
	e.background.Go(func() {
		if err := e.scanRoot(ctx, rootID, trigger, true); err != nil && ctx.Err() == nil && !errors.Is(err, context.Canceled) {
			e.Logger.Warn("folder scan failed", "root_id", rootID, "trigger", trigger, "err", err)
		}
	})
}

func (e *Engine) cleanupLoop(ctx context.Context) {
	run := func() {
		// 1. Pending root removals
		remIDs, err := e.Store.FindPendingRemovals(ctx)
		if err == nil {
			for _, id := range remIDs {
				e.Logger.Info("purging removed root", "root_id", id)
				if err := e.Store.PurgeRemovedRoot(ctx, id); err != nil {
					e.Logger.Warn("purge root failed", "root_id", id, "err", err)
				}
			}
		}
		// 2. Pending exclusion cleanups
		exs, err := e.Store.FindPendingExclusionCleanups(ctx)
		if err == nil {
			for _, ex := range exs {
				n, err := e.Store.CleanupExclusion(ctx, ex)
				if err != nil {
					e.Logger.Warn("cleanup exclusion failed", "exclusion_id", ex.ExclusionID, "err", err)
				} else {
					e.Logger.Info("exclusion cleanup complete", "exclusion_id", ex.ExclusionID, "purged_files", n)
				}
			}
		}
	}

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.cleanupWake:
			run()
		case <-ticker.C:
			run()
		}
	}
}

// ScanRoot runs a synchronous inventory, including preview dispatch.
func (e *Engine) ScanRoot(ctx context.Context, rootID, trigger string) error {
	return e.scanRoot(ctx, rootID, trigger, false)
}

func (e *Engine) scanRoot(owner context.Context, rootID, trigger string, async bool) error {
	e.mu.Lock()
	settings, err := e.Store.GetSettings(owner)
	if err != nil || settings.IndexingPaused {
		e.mu.Unlock()
		return err
	}
	// A full walk supersedes previously queued paths. Changes arriving
	// during any walk still get one coalesced follow-up. Periodic ticks
	// remain due until a check or a full walk records an observation.
	if e.activeScans[rootID] != nil {
		if trigger != "periodic" && (trigger != "watch" || e.pendingScans[rootID] == "") {
			e.pendingScans[rootID] = trigger
		}
		e.mu.Unlock()
		return nil
	}
	paths := e.pendingPaths[rootID]
	delete(e.pendingPaths, rootID)
	if trigger == "watch" && len(paths) == 0 {
		e.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancelCause(owner)
	e.activeScans[rootID] = cancel
	e.mu.Unlock()
	defer func() {
		cancel(nil)
		e.mu.Lock()
		delete(e.activeScans, rootID)
		if pending, ok := e.pendingScans[rootID]; ok {
			e.queueScanLocked(rootID, pending)
		}
		e.mu.Unlock()
	}()

	root, err := e.Store.GetRoot(ctx, rootID)
	if err != nil || !root.Enabled || root.RemovalPending {
		return err
	}

	if _, rootEvent := paths[root.AbsolutePath]; rootEvent && trigger == "watch" {
		trigger = "recovery"
	}
	incremental := trigger == "watch" || trigger == "periodic"
	if incremental && (root.Health == "offline" || root.Health == "unknown") {
		return nil
	}

	rootStat, statErr := policy.StatRoot(root.AbsolutePath)
	mountID := ""
	if statErr == nil {
		mountID, statErr = policy.MountIdentity(root.AbsolutePath, rootStat)
	}
	scanStart := store.NowMs()
	var scanID *int64
	if !incremental {
		// Only full inventory walks can satisfy a calendar schedule.
		id, err := e.Store.StartScanRun(ctx, rootID, trigger, mountID)
		if err != nil {
			return err
		}
		scanID = &id
	}
	status, errCode := "interrupted", "walk_interrupted"
	seen, changed, deleted := 0, 0, 0
	var changedRows []int64
	if incremental {
		changedRows = []int64{}
	}
	defer func() {
		finishCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer done()
		dirty := changed+deleted > 0
		var err error
		if trigger == "watch" {
			if ctx.Err() == nil && (status == "interrupted" || status == "partial") {
				e.queueRecovery(rootID)
			}
			if dirty {
				err = e.Store.RecordActivity(finishCtx, rootID, time.Now())
			}
		} else {
			err = e.Store.RecordCheck(finishCtx, rootID, time.Now(), status == "complete", dirty)
		}
		if err != nil {
			e.Logger.Warn("could not update folder check", "root_id", rootID, "err", err)
		}
		if scanID == nil {
			return
		}
		switch context.Cause(ctx) {
		case errScanPaused:
			status, errCode = "interrupted", "paused"
		case errScanStopped:
			status, errCode = "interrupted", "stopped"
		case context.Canceled, context.DeadlineExceeded:
			status, errCode = "interrupted", "walk_interrupted"
		}
		if err := e.Store.FinishScanRun(finishCtx, *scanID, status, seen, changed, deleted, errCode); err != nil {
			e.Logger.Warn("could not finish scan", "scan_id", *scanID, "err", err)
		}
	}()
	if statErr != nil || (root.MountIdentity != "" && root.MountIdentity != mountID) {
		status = "failed"
		if statErr != nil {
			errCode = classifyRootError(statErr)
		} else {
			errCode = "mount_changed"
		}
		_ = e.Store.UpdateRootHealth(ctx, rootID, "offline", nil, nil)
		e.ReloadWatches()
		return errors.New(errCode)
	}
	exclusions, exErr := e.Store.ExclusionPaths(ctx, rootID)
	overrides, ovErr := e.Store.ListCurationOverrides(ctx, rootID)
	if exErr != nil || ovErr != nil {
		status, errCode = "failed", "policy_unavailable"
		return fmt.Errorf("folder policy unavailable")
	}
	ovPaths := make([]string, len(overrides))
	for i, ov := range overrides {
		ovPaths[i] = ov.RelativeFolder
	}

	// Do not block filename inventory on a model probe. Missing vectors
	// are backfilled by the embedding lane once the provider is reachable.
	var genID int64
	if gen, _ := e.Store.GetServingGeneration(ctx); gen != nil && settings.EmbeddingTargetProfileRowID != nil && gen.ProfileRowID == *settings.EmbeddingTargetProfileRowID {
		genID = gen.GenerationID
	}
	var embGranted bool
	if settings.EmbeddingTargetProfileRowID != nil {
		_, embGranted, _ = e.Store.GetRootGrant(ctx, rootID, *settings.EmbeddingTargetProfileRowID)
	}

	lastProgress := time.Now()
	walkErrors := 0
	rootUnreadable := false
	var rootErr error
	checkingAccess := root.Health == "unknown" || root.Health == "offline"

	// The watcher replaces this map atomically and never mutates a published snapshot.
	e.mu.Lock()
	watched := e.watchedDirs
	e.mu.Unlock()
	coverage := e.WatchStatus(rootID)
	dirCount := 1
	reload := !incremental
	var remaining map[string]string
	visit := func(p string, d fs.DirEntry, werr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if werr != nil {
			if p == root.AbsolutePath {
				rootUnreadable = true
				rootErr = werr
			}
			walkErrors++
			return nil
		}
		if p == root.AbsolutePath {
			return nil
		}
		// WalkDir calls us for the root *before* attempting to open it.
		// The first child proves enumeration succeeded, even if later entries fail.
		if checkingAccess && !rootUnreadable {
			checkingAccess = false
			if err := e.Store.UpdateRootHealth(ctx, rootID, "ready", nil, nil); err != nil {
				return err
			}
			e.WakeWorkers()
		}
		relOS, err := filepath.Rel(root.AbsolutePath, p)
		if err != nil {
			return nil
		}
		rel := policy.NormalizeRel(relOS)

		if d.IsDir() {
			if policy.SkipDirName(d.Name()) || policy.IsExcluded(rel, exclusions) {
				return filepath.SkipDir
			}
			if policy.SkipDirectory(d) {
				return filepath.SkipDir
			}
			dirCount++
			if coverage.State == "live" && watched[p] != rootID {
				reload = true
			}
			return nil
		}

		if !d.Type().IsRegular() {
			return nil
		}
		if policy.IsExcluded(rel, exclusions) {
			return nil
		}
		if err := policy.CheckFileSafety(d.Name(), rel); err != nil {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			walkErrors++
			return nil
		}
		if !info.Mode().IsRegular() || policy.IsLinkOrPlaceholder(info) {
			return nil
		}

		fsID, err := policy.FileIdentity(p, info)
		if err != nil {
			walkErrors++
			return nil
		}
		statSig := fileSignature(fsID, info)
		if incremental {
			previous, known := remaining[rel]
			delete(remaining, rel)
			if known && previous == statSig || !known && info.Size() == 0 {
				return nil
			}
		}
		// Empty placeholders are not documents. Forget any previous contents
		// and leave the file on disk for the next write event or scan.
		if info.Size() == 0 {
			removed, err := e.Store.DeleteFileByRelPath(ctx, rootID, rel)
			if err != nil {
				return err
			}
			if removed {
				deleted++
			}
			return nil
		}

		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(d.Name()), "."))
		mimeType := mime.TypeByExtension("." + ext)
		if idx := strings.IndexByte(mimeType, ';'); idx >= 0 {
			mimeType = strings.TrimSpace(mimeType[:idx])
		}
		if policy.ReaderExtension(ext) == "svg" {
			mimeType = "image/svg+xml"
		}
		family := policy.DetectFileFamily(ext, mimeType)

		rec := store.FileRecord{
			RootID:        rootID,
			RelativePath:  rel,
			AbsolutePath:  p,
			Filename:      d.Name(),
			Extension:     ext,
			MimeType:      mimeType,
			FileFamily:    family,
			SizeBytes:     info.Size(),
			FSIdentity:    fsID,
			StatSignature: statSig,
			ModifiedAt:    info.ModTime().UTC().UnixMilli(),
		}

		res, err := e.Store.UpsertFileInventory(ctx, rec, scanID)
		if err != nil {
			walkErrors++
			return nil
		}
		seen++
		if res.Changed {
			changed++
			if incremental {
				changedRows = append(changedRows, res.FileRowID)
			}
		}

		if scanID != nil && time.Since(lastProgress) >= 500*time.Millisecond {
			if err := e.Store.UpdateScanProgress(ctx, *scanID, seen, changed); err != nil {
				return err
			}
			lastProgress = time.Now()
		}

		// Vector-first: enqueue filename embedding immediately when permitted and not overridden!
		if embGranted && genID > 0 && !policy.IsNamesOnlyOverridden(rel, ovPaths) {
			pipeKey := fmt.Sprintf("gen:%d", genID)
			_ = e.Store.EnqueueJob(ctx, res.FileRowID, res.FileRevision, "embed_filename", pipeKey)
		}
		return nil
	}

	// A periodic check compares one metadata snapshot. Live notifications
	// inspect just the reported paths, even on very large roots.
	switch trigger {
	case "watch":
		remaining = make(map[string]string)
		reload, err = e.walkChanges(ctx, root, paths, exclusions, remaining, visit)
	case "periodic":
		remaining, err = e.Store.InventorySignatures(ctx, rootID, "")
		if err == nil {
			err = filepath.WalkDir(root.AbsolutePath, visit)
			// Don't re-enumerate every root on every interval just because
			// the global watch limit was reached. A topology change or
			// failed registration with free capacity warrants a retry.
			reload = reload || coverage.Total != dirCount ||
				(coverage.State != "live" && len(watched) < maxDirectoryWatches)
		}
	default:
		err = filepath.WalkDir(root.AbsolutePath, visit)
	}
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	final, finalErr := policy.StatRoot(root.AbsolutePath)
	if rootUnreadable || finalErr != nil || !os.SameFile(rootStat, final) {
		status = "failed"
		switch {
		case rootErr != nil:
			errCode = classifyRootError(rootErr)
		case finalErr != nil:
			errCode = classifyRootError(finalErr)
		default:
			errCode = "root_unreadable"
		}
		_ = e.Store.UpdateRootHealth(ctx, rootID, "offline", nil, nil)
		e.ReloadWatches()
		return errors.New(errCode)
	}
	if walkErrors > 0 {
		status, errCode = "partial", fmt.Sprintf("walk_errors:%d", walkErrors)
		_ = e.Store.UpdateRootHealth(ctx, rootID, "degraded", nil, nil)
	} else {
		var missing int
		if incremental {
			missing, err = e.reconcileChanges(ctx, root, rootStat, remaining, exclusions, scanStart)
		} else {
			missing, err = e.Store.ReconcileDeletedFiles(ctx, rootID, *scanID, scanStart)
		}
		deleted += missing
		if err != nil {
			return err
		}
		if !incremental {
			now := store.NowMs()
			if err = e.Store.UpdateRootHealth(ctx, rootID, "ready", &now, nil); err != nil {
				return err
			}
		}
		status, errCode = "complete", ""
	}
	if reload {
		e.ReloadWatches()
	}
	if incremental && changed+deleted == 0 {
		return nil
	}
	e.Logger.Info("scan finished", "trigger", trigger,
		"root_id", rootID, "status", status,
		"seen", seen, "changed", changed, "deleted", deleted,
	)

	e.WakeWorkers()
	if async && settings.SummarizerProfileRowID != nil {
		e.queueCuration(owner, ctx, rootID, changedRows)
	} else {
		e.curate(ctx, rootID, changedRows)
	}
	return ctx.Err()
}

func classifyRootError(err error) string {
	if errors.Is(err, fs.ErrPermission) {
		return "root_permission_denied"
	}
	return "root_unreadable"
}

func fileSignature(identity string, info os.FileInfo) string {
	return fmt.Sprintf("%s:%d:%d", identity, info.Size(), info.ModTime().UTC().UnixNano())
}

func matchesSignature(file *os.File, info os.FileInfo, expected string) bool {
	id, err := policy.OpenFileIdentity(file, info)
	return err == nil && fileSignature(id, info) == expected
}
