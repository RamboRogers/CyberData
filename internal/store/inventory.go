// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import "context"

// WatchStatus describes current directory registrations, not file counts.
// A partial walk may leave Total as a lower bound.
type WatchStatus struct {
	State    string `json:"state"`
	Watched  int    `json:"watched"`
	Total    int    `json:"total"`
	Checking bool   `json:"checking"`
}

// InventorySignatures reads only the metadata needed to spot changes. A
// nonempty scope limits the query to one exact path and its descendants.
// The range uses SQLite's binary collation ('/' immediately precedes '0')
// so names containing %, _ or glob characters remain literal and indexed.
func (s *Store) InventorySignatures(ctx context.Context, rootID, scope string) (map[string]string, error) {
	const selectPath = "SELECT relative_path, stat_signature FROM files WHERE root_id=?"
	query := selectPath
	args := []any{rootID}
	if scope != "" {
		query += " AND relative_path=? UNION ALL " + selectPath + " AND relative_path >= ? AND relative_path < ?"
		args = append(args, scope, rootID, scope+"/", scope+"0")
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make(map[string]string)
	for rows.Next() {
		var path, sig string
		if err := rows.Scan(&path, &sig); err != nil {
			return nil, err
		}
		entries[path] = sig
	}
	return entries, rows.Err()
}

// Only retire the original observation. A move, replacement, newer scan or
// removed folder invalidates the snapshot, even if the path was reused.
func (s *Store) ForgetMissing(ctx context.Context, rootID, path, signature string, startedAt int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `
		DELETE FROM files WHERE root_id=? AND relative_path=? AND stat_signature=? AND last_seen_at<=?
		AND EXISTS (SELECT 1 FROM roots WHERE root_id=files.root_id AND enabled AND NOT removal_pending)
	`, rootID, path, signature, startedAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
