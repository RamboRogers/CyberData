// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// Jobs are keyed to the primary, even if only a fallback can receive
// previews. A one-page request instead names one specific vision model.
const previewRoutes = `
 SELECT g.root_id, s.summarizer_profile_rowid AS primary_id, m.priority,
     CASE WHEN json_type(p.options_json,'$.modalities')='array'
       AND EXISTS(SELECT 1 FROM json_each(p.options_json,'$.modalities') WHERE value='image' COLLATE NOCASE)
       THEN p.profile_rowid END AS vision_id
 FROM root_model_grants g
 JOIN model_routes m ON m.role='summarizer' AND m.profile_rowid=g.profile_rowid
 JOIN model_profiles p ON p.profile_rowid=g.profile_rowid AND p.approved
 JOIN settings s ON s.singleton=1
 WHERE g.max_payload='selected_content' AND s.summarizer_profile_rowid IS NOT NULL`

const previewRoots = `SELECT root_id,primary_id,MAX(vision_id) IS NOT NULL AS vision
    FROM (` + previewRoutes + `) GROUP BY root_id`

func (s *Store) PreviewRoute(ctx context.Context, rootID string) (primaryID, visionID int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT primary_id, COALESCE(vision_id,0)
        FROM (`+previewRoutes+`) WHERE root_id=? ORDER BY vision_id IS NULL, priority LIMIT 1`, rootID).
		Scan(&primaryID, &visionID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, nil
	}
	return
}

// The inventory walk determines eligibility. The model can recommend
// enrichment, but it cannot suppress a local preview or grant itself access.
func (s *Store) QueueMissingPreviews(ctx context.Context, rootID string, labels map[int64]bool) (int, error) {
	return s.QueuePreviews(ctx, rootID, labels, nil)
}

// A nil selection includes the entire folder. Watcher and periodic checks
// can restrict the same policy and job checks to changed rows.
func (s *Store) QueuePreviews(ctx context.Context, rootID string, labels map[int64]bool, selected []int64) (int, error) {
	var labeled []int64
	for id, enabled := range labels {
		if enabled {
			labeled = append(labeled, id)
		}
	}
	ids, err := json.Marshal(labeled)
	if err != nil {
		return 0, err
	}
	args := []any{string(ids), rootID}
	scope := ""
	if selected != nil {
		if len(selected) == 0 {
			return 0, nil
		}
		ids, err := json.Marshal(selected)
		if err != nil {
			return 0, err
		}
		scope = " AND f.file_rowid IN (SELECT value FROM json_each(?))"
		args = append(args, string(ids))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	// Local previews may predate the first model or its content grant.
	// Upgrade unsummarized selections once without replaying an explicitly
	// cancelled or failed job. Only a permitted vision route can upgrade images.
	rows, err := tx.QueryContext(ctx, `
 WITH routes AS (`+previewRoots+`), labels AS (SELECT value FROM json_each(?))
 SELECT f.file_rowid, f.file_revision, COALESCE(p.primary_id,0),
   COALESCE(sa.method IN ('image_preview','iwork_preview') AND p.vision,0)
 FROM files f JOIN roots r ON r.root_id=f.root_id
 LEFT JOIN samples sa ON sa.file_rowid=f.file_rowid AND sa.file_revision=f.file_revision
 LEFT JOIN summaries su ON su.file_rowid=f.file_rowid AND su.file_revision=f.file_revision
 LEFT JOIN routes p ON p.root_id=f.root_id
 WHERE f.root_id=? `+scope+` AND r.health IN ('ready','degraded') AND `+jobFilePolicy+`
 AND NOT EXISTS(SELECT 1 FROM index_jobs j WHERE j.file_rowid=f.file_rowid AND j.file_revision=f.file_revision
     AND j.kind='refresh_file' AND (j.state IN ('queued','leased') OR `+cancelledJob+` OR
     (j.pipeline_key LIKE 'portable-v1:%' AND j.state='dead')))
 AND (
   (sa.file_rowid IS NOT NULL AND su.file_rowid IS NULL AND p.primary_id IS NOT NULL AND
      CASE WHEN sa.method IN ('image_preview','iwork_preview') THEN p.vision
           ELSE f.file_rowid IN (SELECT value FROM labels) END)
   OR (NOT EXISTS(SELECT 1 FROM index_jobs j WHERE j.file_rowid=f.file_rowid AND j.file_revision=f.file_revision
       AND j.kind='refresh_file' AND j.pipeline_key LIKE 'portable-v1:%'
       AND (j.pipeline_key<>'portable-v1:local' OR p.primary_id IS NULL))
     AND (sa.file_rowid IS NULL OR f.index_state IN ('unsupported','pending','failed')
       OR (sa.method IN ('pdf_text','pdf_text_v2','docx_blocks','pptx_slides','html_text','image_metadata','iwork_metadata')
           AND COALESCE(sa.sample_tokens,0)=0 AND su.file_rowid IS NULL)
       OR EXISTS(SELECT 1 FROM index_jobs j WHERE j.file_rowid=f.file_rowid AND j.file_revision=f.file_revision
         AND j.state='dead' AND j.kind='refresh_file' AND j.error_code IN ('extract_timeout','extract_failed','extract_crash','extract_budget','pdf_unreadable')))))
 ORDER BY f.size_bytes, f.file_rowid`, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	type item struct {
		row, rev, profile int64
		vision            bool
	}
	var batch []item
	for rows.Next() {
		var r item
		if err := rows.Scan(&r.row, &r.rev, &r.profile, &r.vision); err != nil {
			return 0, err
		}
		batch = append(batch, r)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	now := NowMs()
	queued := 0
	for _, r := range batch {
		key := "portable-v1:local"
		if r.profile != 0 {
			key = fmt.Sprintf("portable-v1:p%d", r.profile)
			if r.vision {
				key += ":vision"
			} else if labels[r.row] {
				key += ":label"
			}
		}
		res, err := tx.ExecContext(ctx, `
    INSERT INTO index_jobs(file_rowid,file_revision,kind,pipeline_key,state,run_after,updated_at)
    VALUES(?,?,'refresh_file',?,'queued',?,?) ON CONFLICT DO NOTHING`, r.row, r.rev, key, now, now)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		queued += int(n)
	}
	return queued, tx.Commit()
}

func supersedeOldFailures(ctx context.Context, tx *sql.Tx, id, rev int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE index_jobs SET state='superseded', updated_at=?
   WHERE file_rowid=? AND file_revision=? AND kind='refresh_file' AND state='dead'
     AND error_code IN ('extract_timeout','extract_failed','extract_crash','extract_budget','pdf_unreadable')`, NowMs(), id, rev)
	return err
}

// Record a non-retryable skip without creating a successful sample or
// counting the skipped job as a completed extraction.
func (s *Store) SkipPreview(ctx context.Context, j IndexJob, fileID, reason string) error {
	if reason != "encrypted" && reason != "unsupported" {
		return errors.New("invalid preview outcome")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE files SET index_state='unsupported',
    facts_json=json_object('processing_reason',?),indexed_at=NULL
    WHERE file_id=? AND file_revision=? AND file_rowid IN (SELECT j.file_rowid `+currentJobs+`
       AND j.job_id=? AND j.state='leased' AND j.lease_token=?)`, reason, fileID, j.FileRevision, j.JobID, j.LeaseToken)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrRevisionConflict
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM samples WHERE file_rowid=? AND file_revision=?`, j.FileRowID, j.FileRevision); err != nil {
		return err
	}
	if err := upsertFTSTx(ctx, tx, j.FileRowID); err != nil {
		return err
	}
	if err := supersedeOldFailures(ctx, tx, j.FileRowID, j.FileRevision); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE index_jobs SET state='superseded',error_code=?,lease_token=NULL,lease_expires_at=NULL,updated_at=?
 WHERE job_id=? AND lease_token=?`, reason, NowMs(), j.JobID, j.LeaseToken); err != nil {
		return err
	}
	return tx.Commit()
}

type ProcessingCounts struct {
	Total       int `json:"total"`
	Ready       int `json:"ready"`
	Metadata    int `json:"metadata"`
	Encrypted   int `json:"encrypted"`
	Unsupported int `json:"unsupported"`
	Failed      int `json:"failed"`
	Pending     int `json:"pending"`
	Excluded    int `json:"excluded"`
}

type ProcessingSkip struct {
	FileID string `json:"file_id"`
	Label  string `json:"label"`
	Path   string `json:"relative_path"`
	Reason string `json:"reason"`
}

const processingSQL = `WITH outcomes AS (
 SELECT f.file_id,r.label,f.relative_path,
 CASE WHEN NOT (` + jobFilePolicy + `) OR (f.index_state<>'ready' AND EXISTS(
   SELECT 1 FROM index_jobs j WHERE j.file_rowid=f.file_rowid AND j.file_revision=f.file_revision
   AND j.kind='refresh_file' AND ` + cancelledJob + `)) THEN 'excluded'
 WHEN EXISTS(SELECT 1 FROM index_jobs j WHERE j.file_rowid=f.file_rowid AND j.file_revision=f.file_revision
      AND j.kind='refresh_file' AND j.state IN ('queued','leased')) THEN 'pending'
 WHEN json_extract(f.facts_json,'$.processing_reason')='encrypted' THEN 'encrypted'
 WHEN f.index_state='unsupported' THEN 'unsupported'
 WHEN EXISTS(SELECT 1 FROM index_jobs j WHERE j.file_rowid=f.file_rowid AND j.file_revision=f.file_revision
      AND j.kind='refresh_file' AND j.state='dead') OR f.index_state='failed' THEN 'failed'
 WHEN NOT EXISTS(SELECT 1 FROM samples sa WHERE sa.file_rowid=f.file_rowid AND sa.file_revision=f.file_revision) THEN 'pending'
 WHEN f.index_state='ready' THEN 'ready' ELSE 'metadata' END AS outcome
 FROM files f JOIN roots r ON f.root_id=r.root_id
 WHERE r.enabled AND NOT r.removal_pending AND f.size_bytes>0 AND f.access_state='available' AND f.index_state<>'excluded'
 AND NOT EXISTS(SELECT 1 FROM root_exclusions e WHERE e.root_id=f.root_id AND cyberdata_subtree(f.relative_path,e.relative_path)))`

func (s *Store) Processing(ctx context.Context) (ProcessingCounts, error) {
	var c ProcessingCounts
	err := s.db.QueryRowContext(ctx, processingSQL+`
 SELECT count(*) FILTER (WHERE outcome<>'excluded'),count(*) FILTER (WHERE outcome='ready'),
 count(*) FILTER (WHERE outcome='metadata'),count(*) FILTER (WHERE outcome='encrypted'),
 count(*) FILTER (WHERE outcome='unsupported'),count(*) FILTER (WHERE outcome='failed'),
 count(*) FILTER (WHERE outcome='pending'),count(*) FILTER (WHERE outcome='excluded') FROM outcomes`).
		Scan(&c.Total, &c.Ready, &c.Metadata, &c.Encrypted, &c.Unsupported, &c.Failed, &c.Pending, &c.Excluded)
	return c, err
}

func (s *Store) ProcessingSkips(ctx context.Context, limit, offset int) ([]ProcessingSkip, int, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	const skipped = " FROM outcomes WHERE outcome IN ('encrypted','unsupported')"
	var total int
	if err := tx.QueryRowContext(ctx, processingSQL+" SELECT COUNT(*)"+skipped).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := tx.QueryContext(ctx, processingSQL+" SELECT file_id,label,relative_path,outcome"+skipped+" ORDER BY label,relative_path,file_id LIMIT ? OFFSET ?", limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items := []ProcessingSkip{}
	for rows.Next() {
		var x ProcessingSkip
		if err := rows.Scan(&x.FileID, &x.Label, &x.Path, &x.Reason); err != nil {
			return nil, 0, err
		}
		items = append(items, x)
	}
	return items, total, rows.Err()
}
