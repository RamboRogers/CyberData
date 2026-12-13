// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import "context"

// PDFStats counts documents, not job rows. One revision can have both a
// permitted label request and a local extraction failure.
type PDFStats struct {
	Total       int `json:"total"`
	WithText    int `json:"with_text"`
	VLM         int `json:"vlm"`
	LegacyOCR   int `json:"legacy_ocr"`
	VLMEligible int `json:"vlm_eligible"`
	Failed      int `json:"failed"`
	Eligible    int `json:"eligible"`
	Pending     int `json:"pending"`
}

const pdfExtractionFailure = `j.state = 'dead' AND j.error_code IN
	('extract_crash','extract_timeout','extract_failed','extract_budget')`

const pdfRepairKey = "extract_titles:pdf-refresh-v2"

// Keep the repair count and action on the same set of documents.
// A previous AI request is reusable only for its original, still-approved
// destination. A newly selected model cannot inherit an older request.
const pdfCandidates = `
	WITH documents AS (
		SELECT f.file_rowid, f.file_revision, f.index_state,
			(sa.sample_tokens > 0 OR length(trim(sa.sample_text)) > 0) AS has_text,
			sa.method IN ('pdf_vlm','pdf_vlm_mixed') AS vlm,
			sa.method IN ('pdf_ocr','pdf_mixed') AS legacy_ocr,
			(sa.method = 'pdf_text_v2' AND json_type(f.facts_json,'$.needs_vision') = 'true') AS needs_vision,
			CASE WHEN p.approved AND g.max_payload = 'selected_content'
				AND json_type(p.options_json,'$.modalities') = 'array'
				AND EXISTS (SELECT 1 FROM json_each(p.options_json,'$.modalities') WHERE value = 'image' COLLATE NOCASE)
				THEN 'pdf_vlm:p' || p.profile_rowid END AS vlm_key,
			COUNT(*) FILTER (WHERE j.pipeline_key = 'pdf_vlm:p' || p.profile_rowid) AS vlm_tried,
			(sa.method = 'pdf_text' AND sa.sample_tokens = 0
				AND json_type(f.facts_json,'$.ocr_pages') IS NULL) AS legacy_empty,
			sa.file_rowid IS NULL AS no_sample,
			COUNT(*) FILTER (WHERE ` + pdfExtractionFailure + `) AS failed,
			COUNT(*) FILTER (WHERE j.state='dead' AND j.error_code='pdf_unreadable') AS unreadable,
			COUNT(*) FILTER (WHERE j.state='done' AND j.pipeline_key GLOB 'extract_titles:*') AS completed,
			COUNT(*) FILTER (WHERE j.state IN ('queued','leased')) AS pending,
			COUNT(*) FILTER (WHERE ` + cancelledJob + `) AS cancelled,
			COUNT(*) FILTER (WHERE j.pipeline_key = '` + pdfRepairKey + `') AS already_tried,
			COALESCE(
				MIN(j.job_id) FILTER (WHERE ` + pdfExtractionFailure + `
					AND g.max_payload = 'selected_content' AND p.approved
					AND j.pipeline_key IN ('label_selected:p' || p.profile_rowid,
						'label_selected:p' || p.profile_rowid || ':manual')),
				MIN(j.job_id) FILTER (WHERE ` + pdfExtractionFailure + `
					AND j.pipeline_key GLOB 'extract_titles:*')
			) AS retry_id
		FROM files f JOIN roots r ON r.root_id = f.root_id
		LEFT JOIN samples sa ON sa.file_rowid = f.file_rowid AND sa.file_revision = f.file_revision
		LEFT JOIN index_jobs j ON j.file_rowid = f.file_rowid AND j.file_revision = f.file_revision AND j.kind = 'refresh_file'
		LEFT JOIN model_profiles p ON p.role = 'summarizer'
			AND p.profile_rowid = (SELECT summarizer_profile_rowid FROM settings WHERE singleton = 1)
		LEFT JOIN root_model_grants g ON g.root_id = f.root_id AND g.profile_rowid = p.profile_rowid
		WHERE (f.file_family = 'pdf' OR sa.method IN ('pdf_ocr','pdf_mixed','pdf_text_v2','pdf_vlm','pdf_vlm_mixed')) AND r.health IN ('ready','degraded') AND ` + jobFilePolicy + `
		GROUP BY f.file_rowid
	), candidates AS (
		SELECT *, (index_state <> 'unsupported' AND pending = 0 AND cancelled = 0
			AND vlm_key IS NOT NULL AND vlm_tried = 0 AND (legacy_ocr OR needs_vision)) AS vlm_eligible,
			(index_state <> 'unsupported' AND pending = 0 AND cancelled = 0 AND NOT COALESCE(has_text, 0)
			AND unreadable = 0 AND (legacy_empty OR (no_sample AND (failed > 0 OR completed > 0)))
			AND (retry_id IS NOT NULL OR already_tried = 0)) AS eligible
		FROM documents
	)`

func (s *Store) PDFStats(ctx context.Context) (PDFStats, error) {
	var stats PDFStats
	err := s.db.QueryRowContext(ctx, pdfCandidates+`
		SELECT COUNT(*), COUNT(*) FILTER (WHERE has_text), COUNT(*) FILTER (WHERE vlm),
			COUNT(*) FILTER (WHERE legacy_ocr), COUNT(*) FILTER (WHERE vlm_eligible),
			COUNT(*) FILTER (WHERE failed > 0 OR unreadable > 0), COUNT(*) FILTER (WHERE eligible),
			COUNT(*) FILTER (WHERE pending > 0)
		FROM candidates`).Scan(&stats.Total, &stats.WithText, &stats.VLM, &stats.LegacyOCR, &stats.VLMEligible, &stats.Failed, &stats.Eligible, &stats.Pending)
	return stats, err
}

// QueueVLMRefresh pins a replacement to the approved profile for this
// folder and revision. The old sample remains searchable until replaced.
// Failed or cancelled replacements must be retried explicitly in Activity.
func (s *Store) QueueVLMRefresh(ctx context.Context, profileID int64) (int64, error) {
	if profileID <= 0 {
		return 0, ErrRevisionConflict
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var current bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM settings WHERE singleton=1 AND summarizer_profile_rowid=?)`, profileID).Scan(&current); err != nil {
		return 0, err
	}
	if !current {
		return 0, ErrRevisionConflict
	}
	now := NowMs()
	res, err := tx.ExecContext(ctx, pdfCandidates+`
		INSERT INTO index_jobs(file_rowid,file_revision,kind,pipeline_key,state,run_after,updated_at)
		SELECT file_rowid,file_revision,'refresh_file',vlm_key,'queued',?,?
		FROM candidates WHERE vlm_eligible
		ON CONFLICT(file_rowid,file_revision,kind,pipeline_key) DO NOTHING`, now, now)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

// QueuePDFRepair schedules one refresh per revision. The existing lease gate
// keeps these queued during a pause. Explicit cancellation is respected.
func (s *Store) QueuePDFRepair(ctx context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	// Materialize the selection before changing any of its job rows.
	rows, err := tx.QueryContext(ctx, pdfCandidates+`
		SELECT file_rowid, file_revision, COALESCE(retry_id, 0) FROM candidates WHERE eligible`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	type target struct{ row, revision, retry int64 }
	var targets []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.row, &t.revision, &t.retry); err != nil {
			return 0, err
		}
		targets = append(targets, t)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}

	now := NowMs()
	for _, t := range targets {
		if t.retry != 0 {
			_, err = tx.ExecContext(ctx, `
				UPDATE index_jobs SET state = 'queued', attempts = 0, run_after = ?, error_code = NULL, updated_at = ?
				WHERE job_id = ?`, now, now, t.retry)
		} else {
			_, err = tx.ExecContext(ctx, `
				INSERT INTO index_jobs(file_rowid, file_revision, kind, pipeline_key, state, run_after, updated_at)
				VALUES (?, ?, 'refresh_file', ?, 'queued', ?, ?)`, t.row, t.revision, pdfRepairKey, now, now)
		}
		if err != nil {
			return 0, err
		}

		// Only leftover extraction failures for this revision are redundant.
		// Preserve completions, model errors, and any embedding jobs.
		if _, err := tx.ExecContext(ctx, `
			UPDATE index_jobs AS j SET state = 'superseded', updated_at = ?
			WHERE j.file_rowid = ? AND j.file_revision = ? AND j.kind = 'refresh_file'
				AND `+pdfExtractionFailure, now, t.row, t.revision); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int64(len(targets)), nil
}
