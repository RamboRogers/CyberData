// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"database/sql"

	"github.com/RamboRogers/cyberdata/v2/internal/policy"
)

// The first scan after an upgrade cannot forget an ignored file that still
// exists on disk. Apply the new policy to the catalog once, before workers,
// including paused and offline folders. No source path is opened here.
func migrateDocumentPolicy(ctx context.Context, tx *sql.Tx) error {
	var version int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version >= 2 {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT file_rowid, relative_path, COALESCE(extension,'') FROM files`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var temporary []int64
	type document struct {
		id  int64
		ext string
	}
	var refresh []document
	for rows.Next() {
		var rel string
		var d document
		if err := rows.Scan(&d.id, &rel, &d.ext); err != nil {
			return err
		}
		if policy.IsTemporaryPath(rel) {
			temporary = append(temporary, d.id)
		} else if d.ext == "svg" || policy.ReaderExtension(d.ext) != d.ext {
			refresh = append(refresh, d)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range temporary {
		if _, err := tx.ExecContext(ctx, "DELETE FROM files WHERE file_rowid=?", id); err != nil {
			return err
		}
	}

	// Unchanged stat signatures retain the old family and preview. Retire
	// only obsolete automatic outcomes. The normal queue still enforces
	// exclusions, cancellations, filenames-only folders and model grants.
	for _, d := range refresh {
		res, err := tx.ExecContext(ctx, `UPDATE files SET file_family=?,
			mime_type=CASE WHEN extension IN ('svg','svgz') THEN 'image/svg+xml' ELSE mime_type END,
			index_state='pending'
			WHERE file_rowid=? AND index_state<>'excluded'
			AND json_extract(facts_json,'$.processing_reason') IS NOT 'encrypted'
			AND NOT EXISTS (SELECT 1 FROM samples s WHERE s.file_rowid=files.file_rowid
				AND s.method NOT IN ('svg_labels','zip_directory','text'))`, policy.DetectFileFamily(d.ext, ""), d.id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE index_jobs SET state='superseded',pipeline_key='legacy-' || pipeline_key
			WHERE file_rowid=? AND file_revision=(SELECT file_revision FROM files WHERE file_rowid=?)
			AND kind='refresh_file' AND pipeline_key LIKE 'portable-v1:%'
			AND (state='done' OR (state='superseded' AND error_code='unsupported')
				OR (state='dead' AND error_code IN ('extract_timeout','extract_failed','extract_crash','extract_budget')))`, d.id, d.id); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "PRAGMA user_version = 2")
	return err
}

// Retire automatic JPEG failures once. The next ordinary scan selects a
// fresh pipeline using current folder policy and grants, even if a previous
// profile no longer exists. Never replay a manual request on startup.
func migrateJPEGPreviews(ctx context.Context, tx *sql.Tx) error {
	var version int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version >= 3 {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE index_jobs SET state='superseded', pipeline_key='legacy-' || pipeline_key
		WHERE job_id IN (SELECT j.job_id `+currentJobs+`
			AND j.kind='refresh_file' AND j.state='dead' AND j.error_code='extract_budget'
			AND (j.pipeline_key LIKE 'portable-v1:%' OR j.pipeline_key LIKE 'media-v1:%')
			AND f.extension IN ('jpg','jpeg')
			AND NOT EXISTS (SELECT 1 FROM samples s WHERE s.file_rowid=f.file_rowid))`); err != nil {
		return err
	}
	// Early media builds kept the metadata when the optional pixel pass
	// exceeded its budget. Keep it searchable until an approved vision route
	// is available. A fresh result replaces the marker, even on fallback.
	if _, err := tx.ExecContext(ctx, `UPDATE files SET facts_json=json_set(facts_json,'$.visual_status','retry_jpeg')
		WHERE file_rowid IN (
			SELECT f.file_rowid FROM files f JOIN roots r ON r.root_id=f.root_id
			JOIN samples s ON s.file_rowid=f.file_rowid AND s.file_revision=f.file_revision
			LEFT JOIN summaries su ON su.file_rowid=f.file_rowid
			WHERE f.mime_type='image/jpeg' AND s.method='image_metadata' AND s.extractor_version='media-v1'
			AND json_extract(f.facts_json,'$.visual_status')='unavailable' AND su.profile_rowid IS NULL
			AND `+jobFilePolicy+`)`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "PRAGMA user_version = 3")
	return err
}
