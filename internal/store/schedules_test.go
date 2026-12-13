// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestScheduleCivilTime(t *testing.T) {
	for _, tc := range []struct{ zone, at, after, want string }{
		{"America/New_York", "02:30", "2026-03-08T06:50Z", "2026-03-08T07:00Z"},    // missing hour
		{"America/New_York", "01:30", "2026-11-01T04:30Z", "2026-11-01T05:30Z"},    // first occurrence
		{"America/New_York", "01:30", "2026-11-01T05:30Z", "2026-11-02T06:30Z"},    // no second occurrence
		{"Australia/Lord_Howe", "02:15", "2026-10-03T14:00Z", "2026-10-03T15:30Z"}, // 30-minute gap
		{"Asia/Kathmandu", "00:01", "2026-12-31T16:00Z", "2026-12-31T18:16Z"},
	} {
		const layout = "2006-01-02T15:04Z"
		now, err := time.Parse(layout, tc.after)
		if err != nil {
			t.Fatal(err)
		}
		next, err := dailySchedule(tc.at, tc.zone).nextAfter(now)
		if got := time.UnixMilli(next).UTC().Format(layout); err != nil || got != tc.want {
			t.Errorf("%s %s after %s: got %s (%v), want %s", tc.zone, tc.at, tc.after, got, err, tc.want)
		}
	}
	sc := Schedule{Days: []int{0}, Time: "08:00", Timezone: "UTC"}
	sun := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	if next, err := sc.nextAfter(sun); err != nil || next != sun.AddDate(0, 0, 7).UnixMilli() {
		t.Fatalf("weekly recurrence: got %v, %v", time.UnixMilli(next), err)
	}
}

func TestScheduleMigrationAndEmptyRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "index.db")
	open := func() *Store {
		t.Helper()
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := open()
	if _, err := st.db.Exec(`DROP TABLE scan_schedules; PRAGMA user_version = 0;
		UPDATE settings SET scan_daily_at = '19:45', scan_timezone = 'Europe/Rome';`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	st = open()
	list, err := st.ListSchedules(ctx)
	if err != nil || len(list) != 1 || list[0].Time != "19:45" || list[0].Timezone != "Europe/Rome" || list[0].NextRunAt == nil || len(list[0].Days) != 7 {
		t.Fatalf("bad migration: %+v %v", list, err)
	}
	settings, err := st.GetSettings(ctx)
	if err != nil || settings.ConfigRevision != 1 {
		t.Fatalf("migration must not bypass config bootstrap: %+v, %v", settings, err)
	}
	if err := st.DeleteSchedule(ctx, list[0].ID, "test"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	st = open()
	defer st.Close()
	if list, err := st.ListSchedules(ctx); err != nil || len(list) != 0 {
		t.Fatalf("deleted schedule came back: %+v %v", list, err)
	}
}

func TestScheduleValidationAndFolderRemoval(t *testing.T) {
	ctx := t.Context()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, modify := range []func(*Schedule){
		func(sc *Schedule) { sc.Name = " " },
		func(sc *Schedule) { sc.Timezone = "Unknown/City" },
		func(sc *Schedule) { sc.Timezone = "" },
		func(sc *Schedule) { sc.Time = "24:00" },
		func(sc *Schedule) { sc.Time = "7:00" },
		func(sc *Schedule) { sc.Days = nil },
		func(sc *Schedule) { sc.Days = []int{0, 7} },
		func(sc *Schedule) { sc.Days = []int{0, 0} },
		func(sc *Schedule) { sc.RootID = "missing" },
	} {
		sc := dailySchedule("07:00", "UTC")
		sc.ID = ""
		modify(&sc)
		if _, err := st.SaveSchedule(ctx, sc, "test"); err == nil {
			t.Errorf("accepted invalid schedule: %+v", sc)
		}
	}
	if _, err := st.AddRoot(ctx, "work", t.TempDir(), "Work", "", "test"); err != nil {
		t.Fatal(err)
	}
	sc, err := st.SaveSchedule(ctx, Schedule{Name: "Work", RootID: "work", Enabled: true, Days: []int{5, 1}, Time: "08:30", Timezone: "UTC"}, "test")
	if err != nil || sc.NextRunAt == nil || !slices.Equal(sc.Days, []int{1, 5}) {
		t.Fatalf("creating schedule: %+v, %v", sc, err)
	}
	sc.Enabled = false
	if disabled, err := st.SaveSchedule(ctx, sc, "test"); err != nil || disabled.NextRunAt != nil {
		t.Fatalf("disabling: %+v, %v", disabled, err)
	}
	if err := st.SetSchedule(ctx, "21:00", "Etc/UTC", "test"); err != nil {
		t.Fatal(err)
	}
	if list, err := st.ListSchedules(ctx); err != nil || len(list) != 2 || list[0].Time != "21:00" || list[1].ID != sc.ID {
		t.Fatalf("legacy update overwrote custom schedules: %+v, %v", list, err)
	}
	if err := st.MarkRootForRemoval(ctx, "work", "test"); err != nil {
		t.Fatal(err)
	}
	if list, err := st.ListSchedules(ctx); err != nil || len(list) != 1 || list[0].RootID != "" {
		t.Fatalf("removed folder still scheduled: %+v, %v", list, err)
	}
	if err := st.PurgeRemovedRoot(ctx, "work"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveSchedule(ctx, sc, "test"); !errors.Is(err, ErrNotFound) {
		t.Errorf("stale update recreated a schedule: %v", err)
	}
}

func TestScheduleClaimsCoalesceAfterPauseAndRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "index.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"work", "home", "scanning", "complete"} {
		if _, err := st.AddRoot(ctx, id, t.TempDir(), id, "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.SaveSchedule(ctx, Schedule{Name: "Work", RootID: "work", Enabled: true, Days: []int{1, 5}, Time: "08:30", Timezone: "UTC"}, "test"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().AddDate(0, 0, 20)
	if err := st.SetIndexingPaused(ctx, true, "test"); err != nil {
		t.Fatal(err)
	}
	if ids, err := st.ClaimScheduledRoots(ctx, now); err != nil || len(ids) > 0 {
		t.Fatalf("claimed while paused: %v %v", ids, err)
	}
	if err := st.SetIndexingPaused(ctx, false, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.StartScanRun(ctx, "scanning", "startup", ""); err != nil {
		t.Fatal(err)
	}
	ms := now.UnixMilli()
	if err := st.UpdateRootHealth(ctx, "complete", "ready", &ms, &ms); err != nil {
		t.Fatal(err)
	}
	if ids, err := st.ClaimScheduledRoots(ctx, now); err != nil || !slices.Equal(ids, []string{"home", "work"}) {
		t.Fatalf("overlapping schedule claims: %v %v", ids, err)
	}
	st.Close()
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if ids, err := st.ClaimScheduledRoots(ctx, now); err != nil || len(ids) > 0 {
		t.Fatalf("duplicate claims after restart: %v %v", ids, err)
	}
	list, err := st.ListSchedules(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("stored schedules: %+v, %v", list, err)
	}
	for _, sc := range list {
		if sc.LastRunAt == nil || *sc.LastRunAt != ms || sc.NextRunAt == nil || *sc.NextRunAt <= ms {
			t.Errorf("missed events were not coalesced: %+v", sc)
		}
	}
}
