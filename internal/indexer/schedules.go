// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"context"
	"time"
)

func (e *Engine) scheduleLoop(ctx context.Context) {
	// Let startup scans claim their folders first. Each tick uses the current
	// clock, even if a stale tick was buffered while the computer was asleep.
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			e.checkSchedules(ctx, time.Now())
		}
	}
}

func (e *Engine) checkSchedules(ctx context.Context, now time.Time) {
	roots, err := e.Store.ClaimScheduledRoots(ctx, now)
	if err != nil {
		if ctx.Err() == nil {
			e.Logger.Warn("checking scan schedules", "err", err)
		}
		return
	}
	checks, checkErr := e.Store.ListChecks(ctx, now)
	if checkErr != nil && ctx.Err() == nil {
		e.Logger.Warn("checking periodic intervals", "err", checkErr)
	}
	for _, id := range roots {
		delete(checks, id)
		e.startScan(ctx, id, "scheduled")
	}
	for id, check := range checks {
		if check.NextCheckAt != nil && *check.NextCheckAt <= now.UnixMilli() {
			e.startScan(ctx, id, "periodic")
		}
	}
}
