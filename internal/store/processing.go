// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
	return s.QueuePreviews(ctx, rootID, labels, nil, false)
}

// A nil selection includes the entire folder. Watcher and periodic checks
// can restrict the same policy and job checks to changed rows.
func (s *Store) QueuePreviews(ctx context.Context, rootID string, labels map[int64]bool, selected []int64, ffmpegEnabled bool) (int, error) {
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
	// Queue the eligible rows in one statement so even an initial NAS scan
	// doesn't need a Go allocation and an INSERT per file. A media revision
	// gets one metadata pass, including previously unsupported containers.
	// Only an unresolved, unsummarized item can later gain a visual pass.
	now := NowMs()
	res, err := s.db.ExecContext(ctx, `
 WITH routes AS (`+previewRoots+`), labels AS (SELECT value FROM json_each(?)),
 eligible AS (
   SELECT f.file_rowid, f.file_revision, f.size_bytes, f.index_state, f.facts_json,
          sa.method, sa.sample_tokens, sa.extractor_version,
          (su.file_rowid IS NULL OR su.profile_rowid IS NULL) AS unsummarized,
          p.primary_id, p.vision, f.file_rowid IN (SELECT value FROM labels) AS labeled,
          CASE
            WHEN sa.method IN ('mp4_metadata','matroska_metadata','avi_metadata','asf_metadata','mpegts_metadata','mpegps_metadata','flv_metadata','ogg_metadata','video_frames') THEN 'ffmpeg'
            WHEN sa.method = 'audio_metadata' THEN 'metadata'
            WHEN sa.method = 'raw_metadata' THEN 'native'
            WHEN sa.extractor_version='media-v1' AND sa.method IN ('image_metadata','image_preview') THEN
              CASE WHEN json_extract(f.facts_json,'$.format') IN ('heic','heif','avif') THEN 'ffmpeg'
                   WHEN json_extract(f.facts_json,'$.format') = 'jxl' THEN 'metadata'
                   ELSE 'native' END
            WHEN sa.method IS NOT NULL AND sa.method NOT IN ('image_metadata','image_preview') THEN NULL
            WHEN f.extension IN ('jpg','jpeg','png','gif','webp','tif','tiff','psd','bmp','dng','cr2','cr3','nef','arw','orf','rw2','raf','pef','srw') THEN 'native'
            WHEN f.extension IN ('mp4','m4v','mov','mkv','webm','heic','heif','avif','avi','wmv','asf','m2ts','mts','m2t','mpg','mpeg','vob','flv','f4v','ogv','3gp','3g2') THEN 'ffmpeg'
            WHEN f.extension IN ('m4a','m4b','m4r','mka','flac','mp3','ogg','oga','opus','spx','wav','wave','aif','aiff','aifc','wma','caf','wv','ape','mpc','dsf','dff','jxl') THEN 'metadata'
          END AS media_decoder
   FROM files f JOIN roots r ON r.root_id=f.root_id
   LEFT JOIN samples sa ON sa.file_rowid=f.file_rowid AND sa.file_revision=f.file_revision
   LEFT JOIN summaries su ON su.file_rowid=f.file_rowid AND su.file_revision=f.file_revision
   LEFT JOIN routes p ON p.root_id=f.root_id
   WHERE f.root_id=? `+scope+` AND r.health IN ('ready','degraded') AND `+jobFilePolicy+`
   AND json_extract(f.facts_json,'$.processing_reason') IS NOT 'encrypted'
   AND NOT EXISTS(SELECT 1 FROM index_jobs j WHERE j.file_rowid=f.file_rowid AND j.file_revision=f.file_revision
       AND j.kind='refresh_file' AND (j.state IN ('queued','leased') OR `+cancelledJob+` OR
       (j.state='dead' AND (j.pipeline_key LIKE 'portable-v1:%' OR j.pipeline_key LIKE 'media-v1:%'))))
 ), candidates AS (
   SELECT *, unsummarized AND vision AND (media_decoder='native' OR (media_decoder='ffmpeg' AND ?)) AS can_render
   FROM eligible
 )
 INSERT INTO index_jobs(file_rowid,file_revision,kind,pipeline_key,state,run_after,updated_at)
 SELECT file_rowid, file_revision, 'refresh_file',
   CASE
     WHEN media_decoder IS NOT NULL THEN
       CASE WHEN can_render THEN 'media-v1:p' || primary_id || ':vision' ELSE 'media-v1:local' END
     WHEN primary_id IS NULL THEN 'portable-v1:local'
     ELSE 'portable-v1:p' || primary_id ||
       CASE WHEN method IN ('image_preview','iwork_preview') AND vision THEN ':vision'
            WHEN labeled THEN ':label' ELSE '' END
   END, 'queued', ?, ?
 FROM candidates c
 WHERE CASE
   WHEN media_decoder IS NOT NULL THEN
     CASE WHEN extractor_version='media-v1' THEN
       can_render AND json_extract(facts_json,'$.visual_status') IN ('no_vision','no_decoder','retry_jpeg')
     ELSE unsummarized AND NOT EXISTS(SELECT 1 FROM index_jobs j WHERE j.file_rowid=c.file_rowid AND j.file_revision=c.file_revision
         AND j.kind='refresh_file' AND j.pipeline_key LIKE 'media-v1:%') END
   ELSE
     (method IS NOT NULL AND unsummarized AND primary_id IS NOT NULL AND
       CASE WHEN method IN ('image_preview','iwork_preview') THEN vision ELSE labeled END)
     OR (NOT EXISTS(SELECT 1 FROM index_jobs j WHERE j.file_rowid=c.file_rowid AND j.file_revision=c.file_revision
         AND j.kind='refresh_file' AND j.pipeline_key LIKE 'portable-v1:%'
         AND (j.pipeline_key<>'portable-v1:local' OR c.primary_id IS NULL))
       AND (method IS NULL OR index_state IN ('unsupported','pending','failed')
         OR (method IN ('pdf_text','pdf_text_v2','docx_blocks','pptx_slides','html_text','image_metadata','iwork_metadata')
             AND COALESCE(sample_tokens,0)=0 AND unsummarized)
         OR EXISTS(SELECT 1 FROM index_jobs j WHERE j.file_rowid=c.file_rowid AND j.file_revision=c.file_revision
           AND j.state='dead' AND j.kind='refresh_file' AND j.error_code IN ('extract_timeout','extract_failed','extract_crash','extract_budget','pdf_unreadable'))))
 END
 ORDER BY size_bytes, file_rowid
 -- A stale grant or a mislabeled HEIC can yield metadata from a vision job.
 -- Reuse that key when the required permission or decoder becomes available.
 ON CONFLICT(file_rowid,file_revision,kind,pipeline_key) DO UPDATE SET
    state='queued', attempts=0, run_after=excluded.run_after, updated_at=excluded.updated_at, error_code=NULL
 WHERE index_jobs.state='done' AND excluded.pipeline_key LIKE 'media-v1:p%:vision'`, append(args, ffmpegEnabled, now, now)...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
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
