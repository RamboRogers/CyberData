// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"

	"github.com/RamboRogers/cyberdata/internal/policy"
	"modernc.org/sqlite"
)

// SQLite's LIKE and NOCASE do not implement the same path boundaries and
// Unicode folding as the filesystem policy. Apply the existing rule before
// counting, paginating or claiming a job, including during exclusion cleanup.
func init() {
	sqlite.MustRegisterDeterministicScalarFunction("cyberdata_subtree", 2,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			path, pathOK := args[0].(string)
			rule, ruleOK := args[1].(string)
			if !pathOK || !ruleOK || policy.MatchSubtree(path, rule) {
				return int64(1), nil
			}
			return int64(0), nil
		})
}

const jobFilePolicy = `
	r.enabled = 1 AND r.removal_pending = 0 AND f.size_bytes > 0 AND f.access_state = 'available' AND f.index_state <> 'excluded'
	AND NOT EXISTS (SELECT 1 FROM root_exclusions x WHERE x.root_id = f.root_id
	    AND cyberdata_subtree(f.relative_path, x.relative_path))
	AND NOT EXISTS (SELECT 1 FROM curation_overrides o WHERE o.root_id = f.root_id
	    AND (o.relative_folder = '' OR cyberdata_subtree(f.relative_path, o.relative_folder)))`

const currentJobs = " FROM index_jobs j" + jobJoins

const jobJoins = `
	JOIN files f ON f.file_rowid = j.file_rowid AND f.file_revision = j.file_revision
	JOIN roots r ON r.root_id = f.root_id
	WHERE ` + jobFilePolicy + `
	AND (j.kind = 'refresh_file'
	    OR (SELECT embedding_target_profile_rowid FROM settings WHERE singleton = 1) IS NULL
	    OR (j.pipeline_key = 'gen:' || ` + targetGenerationID + ` AND EXISTS (
	        SELECT 1 FROM root_model_grants g WHERE g.root_id = f.root_id
	        AND g.profile_rowid = (SELECT embedding_target_profile_rowid FROM settings WHERE singleton = 1)
	        AND (j.kind = 'embed_filename' OR g.max_payload = 'selected_content'))))`

// Preserve the unique pipeline key when a user cancels work. A rescan of the
// same revision must not silently requeue it. Other superseded jobs stay hidden.
const cancelledJob = `(j.state = 'superseded' AND j.error_code = 'user_cancelled')`

var (
	ErrInvalidActivityFilter = errors.New("invalid activity filter or page")
	ErrJobUnavailable        = errors.New("this job is no longer available for that action")
)

type ActivityJob struct {
	JobID         int64  `json:"job_id"`
	FileID        string `json:"file_id"`
	RootID        string `json:"root_id"`
	Label         string `json:"label"`
	RelativePath  string `json:"relative_path"`
	Kind          string `json:"kind"`
	State         string `json:"state"`
	Attempts      int    `json:"attempts"`
	RunAfter      int64  `json:"run_after"`
	UpdatedAt     int64  `json:"updated_at"`
	ErrorCode     string `json:"error_code"`
	BlockedReason string `json:"blocked_reason"`
}

type ActivityScan struct {
	ScanRun
	Label string `json:"label"`
}

type Activity struct {
	Failures map[string]int `json:"failures,omitempty"`
	Jobs     []ActivityJob  `json:"jobs"`
	Total    int            `json:"total"`
	Scans    []ActivityScan `json:"scans"`
}

func (s *Store) GetActivity(ctx context.Context, state, rootID, code string, limit, offset int) (Activity, error) {
	out := Activity{Jobs: []ActivityJob{}, Scans: []ActivityScan{}}
	if code != "" && state != "dead" || limit < 1 || limit > 100 || offset < 0 {
		return out, ErrInvalidActivityFilter
	}

	filter := currentJobs
	var args []any
	if rootID != "" {
		filter += " AND f.root_id = ?"
		args = append(args, rootID)
	}
	switch state {
	case "", "active":
		filter += " AND j.state IN ('queued', 'leased')"
	case "all":
		filter += " AND (j.state <> 'superseded' OR " + cancelledJob + ")"
	case "queued", "leased", "dead", "done":
		filter += " AND j.state = ?"
		args = append(args, state)
	case "cancelled":
		filter += " AND " + cancelledJob
	default:
		return out, ErrInvalidActivityFilter
	}

	// Counts and page contents refer to the same instant even as workers finish.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if state == "dead" {
		counts, err := tx.QueryContext(ctx, "SELECT COALESCE(j.error_code,'unknown'), COUNT(*)"+filter+" GROUP BY j.error_code", args...)
		if err != nil {
			return out, err
		}
		defer counts.Close()
		out.Failures = map[string]int{}
		for counts.Next() {
			var reason string
			var n int
			if err := counts.Scan(&reason, &n); err != nil {
				return out, err
			}
			out.Failures[reason] = n
		}
		if err := counts.Err(); err != nil {
			return out, err
		}
		if code != "" {
			filter += " AND COALESCE(j.error_code,'unknown') = ?"
			args = append(args, code)
		}
	}
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*)"+filter, args...).Scan(&out.Total); err != nil {
		return out, err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT j.job_id, f.file_id, f.root_id, r.label, f.relative_path, j.kind, j.state,
		       j.attempts, j.run_after, j.updated_at, COALESCE(j.error_code, ''),
		       r.health, (SELECT indexing_paused FROM settings WHERE singleton = 1)
		`+filter+`
		ORDER BY (j.state = 'leased') DESC, j.updated_at DESC, j.job_id DESC
		LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	now := NowMs()
	for rows.Next() {
		var j ActivityJob
		var health string
		var paused bool
		if err := rows.Scan(&j.JobID, &j.FileID, &j.RootID, &j.Label, &j.RelativePath, &j.Kind, &j.State,
			&j.Attempts, &j.RunAfter, &j.UpdatedAt, &j.ErrorCode, &health, &paused); err != nil {
			return out, err
		}
		switch j.State {
		case "superseded":
			j.State, j.ErrorCode = "cancelled", ""
		case "queued":
			switch {
			case paused:
				j.BlockedReason = "paused"
			case health == "unknown" || health == "offline":
				j.BlockedReason = health
			case j.RunAfter > now:
				j.BlockedReason = "retry"
			}
		}
		out.Jobs = append(out.Jobs, j)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}

	scans, err := tx.QueryContext(ctx, `
		SELECT s.scan_id, s.root_id, r.label, s.trigger_kind, s.status, s.started_at, s.finished_at,
		       s.files_seen, s.files_changed, s.files_deleted, COALESCE(s.error_code, '')
		FROM scan_runs s JOIN roots r ON r.root_id = s.root_id
		WHERE r.enabled = 1 AND r.removal_pending = 0 AND (? = '' OR s.root_id = ?)
		ORDER BY (s.status = 'running') DESC, s.scan_id DESC LIMIT 20`, rootID, rootID)
	if err != nil {
		return out, err
	}
	defer scans.Close()
	for scans.Next() {
		var scan ActivityScan
		if err := scans.Scan(&scan.ScanID, &scan.RootID, &scan.Label, &scan.TriggerKind,
			&scan.Status, &scan.StartedAt, &scan.FinishedAt, &scan.FilesSeen, &scan.FilesChanged,
			&scan.FilesDeleted, &scan.ErrorCode); err != nil {
			return out, err
		}
		out.Scans = append(out.Scans, scan)
	}
	return out, scans.Err()
}

func (s *Store) CancelJob(ctx context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `
		UPDATE index_jobs SET state = 'superseded', error_code = 'user_cancelled', updated_at = ?
		WHERE job_id IN (SELECT j.job_id `+currentJobs+`
		    AND j.job_id = ? AND j.state = 'queued')`, NowMs(), id)
	return checkJobUpdate(res, err)
}

func (s *Store) RetryJob(ctx context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := NowMs()
	res, err := s.db.ExecContext(ctx, `
		UPDATE index_jobs SET state = 'queued', attempts = CASE WHEN state = 'queued' THEN attempts ELSE 0 END,
		    run_after = ?, updated_at = ?, error_code = NULL
		WHERE job_id IN (SELECT j.job_id `+currentJobs+`
		    AND j.job_id = ? AND (j.state = 'dead' OR `+cancelledJob+`
		    OR (j.state = 'queued' AND j.run_after > ?)))`, now, now, id, now)
	return checkJobUpdate(res, err)
}

func checkJobUpdate(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrJobUnavailable
	}
	return err
}
