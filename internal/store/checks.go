// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// CheckStatus is independent of calendar schedules. A full scan also counts
// as a check, but a watcher event only tells us about the paths it reported.
type CheckStatus struct {
	Profile         string `json:"profile"`
	IntervalMinutes int    `json:"interval_minutes"`
	LastCheckedAt   *int64 `json:"last_checked_at,omitempty"`
	NextCheckAt     *int64 `json:"next_check_at,omitempty"`
}

var fixedMinutes = map[string]int{"realtime": 5, "balanced": 15, "efficient": 60, "archive": 1440}

func (s *Store) SetCheckProfile(ctx context.Context, rootID, profile string, minutes *int, actor string) error {
	if profile == "custom" {
		if minutes == nil || *minutes < 1 || *minutes > 1440 {
			return errors.New("choose a whole number of minutes from 1 to 1440")
		}
	} else if minutes != nil || (profile != "automatic" && fixedMinutes[profile] == 0) {
		return errors.New("choose a valid check profile and specify minutes only for custom checks")
	}
	_, err := s.UpdateSettings(ctx, 0, actor, "set_check_profile", rootID, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO root_checks(root_id, profile, custom_minutes)
			SELECT root_id, ?, ? FROM roots WHERE root_id = ? AND enabled AND NOT removal_pending
			ON CONFLICT(root_id) DO UPDATE SET profile = excluded.profile, custom_minutes = excluded.custom_minutes`,
			profile, minutes, rootID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrNotFound
		}
		return nil
	})
	return err
}

// Require two changed batches in the last 15 minutes for the busiest tier.
// A new folder starts at 15 minutes even if its first inventory was empty.
func automaticMinutes(now time.Time, previousChange, quietSince *int64) int {
	switch {
	case previousChange != nil && *previousChange > now.Add(-15*time.Minute).UnixMilli():
		return 5
	case quietSince != nil && *quietSince <= now.Add(-72*time.Hour).UnixMilli():
		return 240
	case quietSince != nil && *quietSince <= now.Add(-4*time.Hour).UnixMilli():
		return 60
	default:
		return 15
	}
}

func (s *Store) ListChecks(ctx context.Context, now time.Time) (map[string]CheckStatus, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.root_id, COALESCE(c.profile, 'balanced'), COALESCE(c.custom_minutes, 0),
		       r.last_complete_scan_at, c.last_checked_at, c.last_attempt_at, c.previous_change_at,
		       COALESCE(c.last_change_at, c.first_observed_at, r.last_complete_scan_at),
		       r.health IN ('ready', 'degraded') AND NOT (SELECT indexing_paused FROM settings WHERE singleton = 1)
		FROM roots r LEFT JOIN root_checks c ON c.root_id = r.root_id
		WHERE r.enabled AND NOT r.removal_pending`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]CheckStatus)
	for rows.Next() {
		var id string
		var c CheckStatus
		var full, attempt, previous, quietSince *int64
		var eligible bool
		if err := rows.Scan(&id, &c.Profile, &c.IntervalMinutes, &full, &c.LastCheckedAt, &attempt, &previous, &quietSince, &eligible); err != nil {
			return nil, err
		}
		switch c.Profile {
		case "automatic":
			c.IntervalMinutes = automaticMinutes(now, previous, quietSince)
		case "custom": // Validated at write time.
		default:
			c.IntervalMinutes = fixedMinutes[c.Profile]
		}
		if full != nil && (c.LastCheckedAt == nil || *full > *c.LastCheckedAt) {
			c.LastCheckedAt = full
		}
		if c.LastCheckedAt != nil && (attempt == nil || *c.LastCheckedAt > *attempt) {
			attempt = c.LastCheckedAt
		}
		if eligible && attempt != nil {
			next := *attempt + int64(c.IntervalMinutes)*time.Minute.Milliseconds()
			c.NextCheckAt = &next
		}
		out[id] = c
	}
	return out, rows.Err()
}

func (s *Store) RecordCheck(ctx context.Context, rootID string, at time.Time, complete, changed bool) error {
	ms := at.UnixMilli()
	var checked, change *int64
	if complete {
		checked = &ms
	}
	if changed {
		change = &ms
	}
	return s.recordObservation(ctx, rootID, ms, &ms, checked, change)
}

func (s *Store) RecordActivity(ctx context.Context, rootID string, at time.Time) error {
	ms := at.UnixMilli()
	return s.recordObservation(ctx, rootID, ms, nil, nil, &ms)
}

// Preserve policy edits and the quiet-time baseline across unchanged scans.
// A late event for a removed root must never recreate its settings.
func (s *Store) recordObservation(ctx context.Context, rootID string, at int64, attempted, checked, change *int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO root_checks(root_id, first_observed_at, last_attempt_at, last_checked_at, last_change_at)
		SELECT root_id, ?, ?, ?, ? FROM roots WHERE root_id = ? AND enabled AND NOT removal_pending
		ON CONFLICT(root_id) DO UPDATE SET
			first_observed_at = COALESCE(first_observed_at, excluded.first_observed_at),
			last_attempt_at = COALESCE(excluded.last_attempt_at, last_attempt_at),
			last_checked_at = COALESCE(excluded.last_checked_at, last_checked_at),
			previous_change_at = CASE WHEN excluded.last_change_at IS NOT NULL THEN last_change_at ELSE previous_change_at END,
			last_change_at = COALESCE(excluded.last_change_at, last_change_at)`,
		at, attempted, checked, change, rootID)
	return err
}
