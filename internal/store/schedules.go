// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type Schedule struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	RootID    string `json:"root_id"`
	Enabled   bool   `json:"enabled"`
	Days      []int  `json:"days"` // Sunday = 0
	Time      string `json:"time"`
	Timezone  string `json:"timezone"`
	LastRunAt *int64 `json:"last_run_at,omitempty"`
	NextRunAt *int64 `json:"next_run_at,omitempty"`
}

func dailySchedule(at, zone string) Schedule {
	return Schedule{ID: "daily", Name: "Daily scan", Enabled: true, Days: []int{0, 1, 2, 3, 4, 5, 6}, Time: at, Timezone: zone}
}

// nextAfter works in calendar days, not 24-hour increments. Resolve the wall
// clock using the earlier offset first so a repeated hour fires only once.
// If the clock skips over the requested time, use the start of the new zone.
func (sc Schedule) nextAfter(now time.Time) (int64, error) {
	clock, err := time.Parse("15:04", sc.Time)
	if err != nil || len(sc.Time) != 5 {
		return 0, errors.New("choose a valid time in HH:MM format")
	}
	loc, err := time.LoadLocation(sc.Timezone)
	if err != nil || sc.Timezone == "" || sc.Timezone == "Local" {
		return 0, errors.New("choose a valid IANA time zone, such as America/New_York or UTC")
	}
	y, m, d := now.In(loc).Date()
	wall := time.Date(y, m, d, clock.Hour(), clock.Minute(), 0, 0, time.UTC)
	for i := 0; i <= 7; i, wall = i+1, wall.AddDate(0, 0, 1) {
		if !slices.Contains(sc.Days, int(wall.Weekday())) {
			continue
		}
		_, before := wall.Add(-24 * time.Hour).In(loc).Zone()
		next := wall.Add(-time.Duration(before) * time.Second).In(loc)
		if _, after := next.Zone(); after != before {
			start, _ := next.ZoneBounds()
			next = wall.Add(-time.Duration(after) * time.Second)
			if next.Before(start) {
				next = start
			}
		}
		if next.After(now) {
			return next.UnixMilli(), nil
		}
	}
	return 0, errors.New("select at least one day")
}

// InitSchedules imports the former singleton exactly once. In particular,
// deleting the last schedule must not recreate it on the next launch.
func (s *Store) InitSchedules() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version >= 1 {
		return err
	}
	var at, zone string
	if err := tx.QueryRow("SELECT scan_daily_at, scan_timezone FROM settings WHERE singleton = 1").Scan(&at, &zone); err != nil {
		return err
	}
	// Legacy settings accepted unvalidated text. Preserve the old fallbacks
	// for invalid values rather than making an existing database unopenable.
	if t, err := time.Parse("15:04", at); err == nil {
		at = t.Format("15:04")
	} else {
		at = "03:00"
	}
	if _, err := time.LoadLocation(zone); err != nil || zone == "" || zone == "Local" {
		zone = "UTC"
	}
	sc := dailySchedule(at, zone)
	if err := sc.save(context.Background(), tx); err != nil {
		return fmt.Errorf("migrate scan schedule: %w", err)
	}
	if _, err := tx.Exec("PRAGMA user_version = 1"); err != nil {
		return err
	}
	return tx.Commit()
}

// SetSchedule keeps the original YAML bootstrap and dashboard endpoint working
// without replacing any additional schedules.
func (s *Store) SetSchedule(ctx context.Context, dailyAt, tz, actor string) error {
	sc := dailySchedule(dailyAt, tz)
	_, err := s.UpdateSettings(ctx, 0, actor, "update_schedule", sc.ID, func(tx *sql.Tx) error {
		return sc.save(ctx, tx)
	})
	return err
}

func (s *Store) SaveSchedule(ctx context.Context, sc Schedule, actor string) (Schedule, error) {
	create := sc.ID == ""
	action := "update_schedule"
	if create {
		sc.ID, action = NewID("schedule_"), "add_schedule"
	}
	_, err := s.UpdateSettings(ctx, 0, actor, action, sc.ID, func(tx *sql.Tx) error {
		if !create {
			var exists bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM scan_schedules WHERE id = ?)", sc.ID).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return ErrNotFound
			}
		}
		return sc.save(ctx, tx)
	})
	return sc, err
}

func (sc *Schedule) save(ctx context.Context, tx *sql.Tx) error {
	sc.Name = strings.TrimSpace(sc.Name)
	if sc.Name == "" || utf8.RuneCountInString(sc.Name) > 80 || strings.ContainsAny(sc.Name, "\x00\r\n") {
		return errors.New("enter a schedule name between 1 and 80 characters")
	}
	mask := 0
	for _, day := range sc.Days {
		if day < 0 || day > 6 || mask&(1<<day) != 0 {
			return errors.New("select each weekday at most once, from Sunday (0) through Saturday (6)")
		}
		mask |= 1 << day
	}
	slices.Sort(sc.Days)
	next, err := sc.nextAfter(time.Now())
	if err != nil {
		return err
	}
	sc.NextRunAt = nil
	if sc.Enabled {
		sc.NextRunAt = &next
	}
	if sc.RootID != "" {
		var valid bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM roots WHERE root_id = ? AND enabled AND NOT removal_pending)", sc.RootID).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return errors.New("choose a watched folder")
		}
	}
	if sc.ID == "daily" {
		if _, err := tx.ExecContext(ctx, "UPDATE settings SET scan_daily_at = ?, scan_timezone = ? WHERE singleton = 1", sc.Time, sc.Timezone); err != nil {
			return err
		}
	}
	// Keep a pending catch-up when the operator edits only the display name.
	return tx.QueryRowContext(ctx, `
		INSERT INTO scan_schedules(id, name, root_id, enabled, day_mask, local_time, timezone, next_run_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name, root_id = excluded.root_id, enabled = excluded.enabled,
			day_mask = excluded.day_mask, local_time = excluded.local_time, timezone = excluded.timezone,
			next_run_at = CASE WHEN root_id IS excluded.root_id AND enabled = excluded.enabled
				AND day_mask = excluded.day_mask AND local_time = excluded.local_time AND timezone = excluded.timezone
				THEN next_run_at ELSE excluded.next_run_at END
		RETURNING last_run_at, next_run_at`, sc.ID, sc.Name, nullableStr(sc.RootID), sc.Enabled, mask, sc.Time, sc.Timezone, sc.NextRunAt).
		Scan(&sc.LastRunAt, &sc.NextRunAt)
}

func (s *Store) DeleteSchedule(ctx context.Context, id, actor string) error {
	_, err := s.UpdateSettings(ctx, 0, actor, "delete_schedule", id, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "DELETE FROM scan_schedules WHERE id = ?", id)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
	return err
}

const scheduleQuery = `
	SELECT id, name, COALESCE(root_id,''), enabled, day_mask, local_time, timezone, last_run_at, next_run_at
	FROM scan_schedules WHERE (root_id IS NULL OR root_id IN (SELECT root_id FROM roots WHERE enabled AND NOT removal_pending))`

func readSchedules(rows *sql.Rows, err error) ([]Schedule, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		var sc Schedule
		var mask int
		if err := rows.Scan(&sc.ID, &sc.Name, &sc.RootID, &sc.Enabled, &mask, &sc.Time, &sc.Timezone, &sc.LastRunAt, &sc.NextRunAt); err != nil {
			return nil, err
		}
		for day := range 7 {
			if mask&(1<<day) != 0 {
				sc.Days = append(sc.Days, day)
			}
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

func (s *Store) ListSchedules(ctx context.Context) ([]Schedule, error) {
	return readSchedules(s.db.QueryContext(ctx, scheduleQuery+" ORDER BY enabled DESC, next_run_at, name COLLATE NOCASE, id"))
}

// ClaimScheduledRoots advances missed occurrences together, never replaying
// a backlog. A startup, recovery or other scan that already covered the
// requested time satisfies the schedule. The daemon rescans on restart if it
// stops between committing these claims and dispatching the scans.
func (s *Store) ClaimScheduledRoots(ctx context.Context, now time.Time) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	due, err := readSchedules(tx.QueryContext(ctx, scheduleQuery+`
		AND next_run_at <= ? AND (SELECT indexing_paused FROM settings WHERE singleton = 1) = 0`, now.UnixMilli()))
	if err != nil || len(due) == 0 {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT r.root_id FROM roots r JOIN scan_schedules sc ON sc.root_id IS NULL OR sc.root_id = r.root_id
		WHERE r.enabled AND NOT r.removal_pending AND sc.next_run_at <= ?
		  AND COALESCE(r.last_complete_scan_at, 0) < sc.next_run_at
		  AND NOT EXISTS (SELECT 1 FROM scan_runs sr WHERE sr.root_id = r.root_id
		    AND (sr.status = 'running' OR (sr.started_at >= sc.next_run_at AND sr.status <> 'interrupted')))
		ORDER BY r.root_id`, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, sc := range due {
		next, err := sc.nextAfter(now)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE scan_schedules SET last_run_at = ?, next_run_at = ? WHERE id = ?", now.UnixMilli(), next, sc.ID); err != nil {
			return nil, err
		}
	}
	return ids, tx.Commit()
}
