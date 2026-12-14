// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"context"
	"errors"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

const (
	modelLease = 240 * time.Second
	// Leave room for a cold PDF extraction (55s), validation and commits.
	maxModelTime = 150 * time.Second
)

// A failure belongs to one destination. A permanent rejection from the
// primary must not be replayed when retrying a temporarily busy fallback.
type routeFailure struct {
	code     string
	retryAt  int64
	failures map[int64]store.ModelFailure
}

func (r *routeFailure) Error() string { return r.code }

func (r *routeFailure) consider(code string, at int64) {
	if r.retryAt == 0 || at > 0 && at < r.retryAt {
		r.code, r.retryAt = code, at
	}
}

func modelFailure(err error, attempts, maxRetries int) store.ModelFailure {
	f := store.ModelFailure{Attempts: attempts, Code: models.ErrorCode(err)}
	if models.Retryable(err) && attempts <= maxRetries {
		backoff := 30 * time.Second << min(3, max(0, attempts-1))
		f.RetryAt = time.Now().Add(max(backoff, models.RetryAfter(err))).UnixMilli()
	}
	return f
}

type summaryCall func(context.Context, store.ModelProfile) error

// File jobs resume their per-destination budgets from SQLite. The curator
// uses the same policy and holds only batch fingerprints across retries.
func (e *Engine) trySummarizers(ctx context.Context, route summaryRoute, job store.IndexJob, pdf bool, call summaryCall) error {
	var prior map[int64]store.ModelFailure
	if job.JobID != 0 && job.Attempts > 1 {
		var err error
		prior, err = e.Store.ModelFailures(ctx, job.JobID)
		if err != nil {
			return err
		}
	}
	return e.tryRoute(ctx, route, prior, pdf, call)
}

// Preserve the primary's deadline regardless of the number of backups.
// A fresh pass can reach any remaining destinations if the budget runs out.
func (e *Engine) tryRoute(ctx context.Context, route summaryRoute, prior map[int64]store.ModelFailure, pdf bool, call summaryCall) error {
	if len(route.profiles) == 0 {
		return nil
	}
	if prior == nil {
		prior = map[int64]store.ModelFailure{}
	}
	state := &routeFailure{failures: prior}
	total := maxModelTime
	if pdf {
		total = time.Duration(route.profiles[0].Limits().PDFDocumentTimeoutSeconds) * time.Second
	}
	pass, cancel := context.WithTimeout(ctx, total)
	defer cancel()
	deadline, _ := pass.Deadline()
	for _, p := range route.profiles {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		id := p.ProfileRowID
		limits := p.Limits()
		prev, seen := state.failures[id]
		if seen && (prev.RetryAt == 0 || prev.Attempts > limits.MaxRetries) {
			state.consider(prev.Code, 0)
			continue
		}
		now := store.NowMs()
		if prev.RetryAt > now {
			state.consider(prev.Code, prev.RetryAt)
			continue
		}
		if until := e.cooldownUntil(id); !seen && until > now {
			// Waiting behind other work is not an attempt against this job.
			state.consider("model_unavailable", until)
			continue
		}
		// The per-model and document timers can fire in either order.
		// Avoid charging an untried fallback against an expired budget.
		if pass.Err() != nil || !time.Now().Before(deadline) {
			state.consider("model_timeout", now)
			break
		}
		limit := limits.TimeoutSeconds
		if pdf {
			limit = limits.PDFDocumentTimeoutSeconds
		}
		attempt, stop := context.WithTimeout(pass, time.Duration(limit)*time.Second)
		err := call(attempt, p)
		if attempt.Err() != nil && (err == nil || errors.Is(err, store.ErrRevisionConflict)) {
			err = attempt.Err()
		}
		stop()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil || errors.Is(err, store.ErrRevisionConflict) {
			return err
		}
		f := modelFailure(err, prev.Attempts+1, limits.MaxRetries)
		state.failures[id] = f
		state.consider(f.Code, f.RetryAt)
	}
	return state
}

func (e *Engine) failModelJob(ctx context.Context, j store.IndexJob, err error) {
	if ctx.Err() != nil {
		return
	}
	var failed *routeFailure
	if !errors.As(err, &failed) {
		// A local lookup or commit can also fail after extraction.
		_ = e.Store.FailJob(ctx, j.JobID, j.LeaseToken, "summary_transient", false, 30*time.Second)
		return
	}
	if err := e.Store.FailModelJob(ctx, j, failed.code, failed.retryAt, failed.failures); err != nil && !errors.Is(err, store.ErrRevisionConflict) && ctx.Err() == nil {
		e.Logger.Warn("could not record model failure", "job_id", j.JobID)
	}
}
