// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
)

// ModelFailure records past failed passes through one destination. RetryAt
// is Unix milliseconds, or zero when this destination must be skipped.
type ModelFailure struct {
	Attempts int
	Code     string
	RetryAt  int64
}

func (s *Store) ModelFailures(ctx context.Context, jobID int64) (map[int64]ModelFailure, error) {
	return readModelFailures(ctx, s.db, jobID)
}

type modelFailureReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readModelFailures(ctx context.Context, db modelFailureReader, jobID int64) (map[int64]ModelFailure, error) {
	out := make(map[int64]ModelFailure)
	rows, err := db.QueryContext(ctx, `SELECT profile_rowid, attempts, error_code, retry_at
		FROM job_model_failures WHERE job_id=?`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var f ModelFailure
		if err := rows.Scan(&id, &f.Attempts, &f.Code, &f.RetryAt); err != nil {
			return nil, err
		}
		out[id] = f
	}
	return out, rows.Err()
}

var modelFailureCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// FailModelJob commits the next wake time and the entire failure map together.
// The scheduler applies each profile's budget. The job's aggregate attempt
// count may exceed any one model's limit as fallbacks become eligible.
func (s *Store) FailModelJob(ctx context.Context, job IndexJob, code string, retryAt int64, failures map[int64]ModelFailure) error {
	if retryAt < 0 || !modelFailureCode.MatchString(code) {
		return errors.New("invalid model retry state")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := NowMs()
	state := "queued"
	if retryAt == 0 {
		state = "dead"
	}
	res, err := tx.ExecContext(ctx, `UPDATE index_jobs SET state=?, run_after=?, error_code=?,
		lease_token=NULL, lease_expires_at=NULL, updated_at=?
		WHERE job_id=? AND state='leased' AND lease_token=? AND lease_expires_at>?`,
		state, retryAt, code, now, job.JobID, job.LeaseToken, now)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrRevisionConflict
	}
	if state == "dead" {
		// The terminal transition clears the retry history via trigger.
		return tx.Commit()
	}

	previous, err := readModelFailures(ctx, tx, job.JobID)
	if err != nil {
		return err
	}
	for id, f := range failures {
		if old, ok := previous[id]; ok && f == old {
			continue
		}
		if !modelFailureCode.MatchString(f.Code) {
			return errors.New("invalid model failure code")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO job_model_failures(job_id, profile_rowid, attempts, error_code, retry_at)
			VALUES (?, ?, ?, ?, ?) ON CONFLICT(job_id, profile_rowid) DO UPDATE SET
			attempts=excluded.attempts, error_code=excluded.error_code, retry_at=excluded.retry_at`,
			job.JobID, id, f.Attempts, f.Code, f.RetryAt); err != nil {
			return err
		}
	}
	for id := range previous {
		if _, ok := failures[id]; !ok {
			if _, err := tx.ExecContext(ctx, "DELETE FROM job_model_failures WHERE job_id=? AND profile_rowid=?", job.JobID, id); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
