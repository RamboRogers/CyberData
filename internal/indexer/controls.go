// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"context"
	"errors"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

var (
	errScanStopped = errors.New("scan stopped")
	errScanPaused  = errors.New("indexing paused")
)

// Pause blocks new leases and interrupts inventory walks. In-flight file jobs
// can finish their current bounded operation. Resume reconciles each root once
// to pick up changes made while watches or the daemon were offline.
func (e *Engine) SetPaused(ctx context.Context, paused bool, duration time.Duration) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	var until *int64
	if paused && duration > 0 {
		ms := time.Now().Add(duration).UnixMilli()
		until = &ms
	}
	return e.setPausedLocked(ctx, paused, until, "dashboard")
}

func (e *Engine) setPausedLocked(ctx context.Context, paused bool, until *int64, actor string) error {
	settings, err := e.Store.GetSettings(ctx)
	if err != nil {
		return err
	}
	if !paused && !settings.IndexingPaused {
		return nil
	}
	if err := e.Store.SetPauseUntil(ctx, paused, until, actor); err != nil {
		return err
	}
	if paused {
		clear(e.pendingScans)
		clear(e.pendingPaths)
		for id := range e.curations {
			e.stopCurationLocked(id)
		}
		for _, cancel := range e.activeScans {
			cancel(errScanPaused)
		}
	} else {
		e.queueScanLocked("", "recovery")
		e.WakeWorkers()
	}
	e.ReloadWatches()
	return nil
}

func (e *Engine) resumeIfDue(ctx context.Context) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, err := e.Store.GetSettings(ctx)
	if err == nil && s.IndexingPaused && s.ResumeAt != nil && *s.ResumeAt <= store.NowMs() {
		if err := e.setPausedLocked(ctx, false, nil, "timer"); err != nil {
			e.Logger.Warn("timed resume failed", "err", err)
		}
	}
}

func (e *Engine) StopScan(rootID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.pendingScans, rootID)
	delete(e.pendingPaths, rootID)
	e.stopCurationLocked(rootID)
	if cancel := e.activeScans[rootID]; cancel != nil {
		cancel(errScanStopped)
		return true
	}
	return false
}

func (e *Engine) ActiveScans() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.activeScans)
}

func (e *Engine) queueRecovery(rootID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.queueScanLocked(rootID, "recovery")
}

func (e *Engine) queuePaths(rootID string, paths []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	pending := e.pendingPaths[rootID]
	if pending == nil {
		pending = make(map[string]struct{})
		e.pendingPaths[rootID] = pending
	}
	for _, path := range paths {
		pending[path] = struct{}{}
		// A slow scan can outlast many debounce windows.
		if len(pending) > maxWatchPaths {
			delete(e.pendingPaths, rootID)
			e.queueScanLocked(rootID, "recovery")
			return
		}
	}
	if e.pendingScans[rootID] == "" {
		e.queueScanLocked(rootID, "watch")
	}
}

// Keep the work in a map, not a bounded notification channel. A burst of
// events can cost at most one follow-up pass per active root.
func (e *Engine) queueScanLocked(rootID, trigger string) {
	e.pendingScans[rootID] = trigger
	if e.activeScans[rootID] != nil {
		return
	}
	select {
	case e.scanTrigger <- struct{}{}:
	default:
	}
}

func (e *Engine) scanLoop(ctx context.Context) {
	resume := time.NewTicker(5 * time.Second)
	defer resume.Stop()
	reconnect := time.NewTicker(time.Minute)
	defer reconnect.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-resume.C:
			e.resumeIfDue(ctx)
		case <-reconnect.C:
			// Missing mounts cannot report changes via filesystem watches.
			roots, err := e.Store.ListRoots(ctx, false)
			if err == nil {
				for _, r := range roots {
					if r.Enabled && r.Health == "offline" {
						e.startScan(ctx, r.RootID, "recovery")
					}
				}
			}
		case <-e.scanTrigger:
			e.mu.Lock()
			batch := e.pendingScans
			e.pendingScans = make(map[string]string)
			e.mu.Unlock()
			if trigger, all := batch[""]; all {
				delete(batch, "")
				roots, err := e.Store.ListRoots(ctx, false)
				if err != nil {
					e.Logger.Warn("scan request failed", "err", err)
					continue
				}
				for _, r := range roots {
					if r.Enabled {
						batch[r.RootID] = trigger
					}
				}
			}
			for id, trigger := range batch {
				e.startScan(ctx, id, trigger)
			}
		}
	}
}
