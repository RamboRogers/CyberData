// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"errors"
	"testing"
	"time"
)

func TestCheckProfilesMigrateAndPersist(t *testing.T) {
	ctx := t.Context()
	st := activityStore(t)
	at := time.Now().Truncate(time.Millisecond)
	full := at.UnixMilli()
	if err := st.UpdateRootHealth(ctx, "one", "ready", &full, nil); err != nil {
		t.Fatal(err)
	}
	// Simulate reopening an existing database from before per-folder checks.
	if _, err := st.db.Exec("DROP TABLE root_checks"); err != nil {
		t.Fatal(err)
	}
	path := st.DBPath()
	st.Close()
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	list, err := st.ListChecks(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	got := list["one"]
	if got.Profile != "balanced" || got.IntervalMinutes != 15 || got.LastCheckedAt == nil || *got.LastCheckedAt != full ||
		got.NextCheckAt == nil || *got.NextCheckAt != at.Add(15*time.Minute).UnixMilli() {
		t.Fatalf("legacy folder lost its baseline: %+v", got)
	}
	if unscanned := list["two"]; unscanned.Profile != "balanced" || unscanned.NextCheckAt != nil {
		t.Fatalf("scheduled before initial scan: %+v", unscanned)
	}
	for profile, minutes := range map[string]int{"realtime": 5, "balanced": 15, "efficient": 60, "archive": 1440} {
		if err := st.SetCheckProfile(ctx, "one", profile, nil, "test"); err != nil {
			t.Fatal(err)
		}
		list, err := st.ListChecks(ctx, at)
		c := list["one"]
		if err != nil || c.Profile != profile || c.IntervalMinutes != minutes || c.NextCheckAt == nil ||
			*c.NextCheckAt != at.Add(time.Duration(minutes)*time.Minute).UnixMilli() {
			t.Fatalf("%s: %+v, %v", profile, c, err)
		}
	}
	custom := 38
	if err := st.SetCheckProfile(ctx, "one", "custom", &custom, "test"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	stats, err := reopened.GetRootStats(ctx, []string{"one"}, nil)
	if err != nil || len(stats) != 1 || stats[0].Check.Profile != "custom" || stats[0].Check.IntervalMinutes != custom || stats[0].NextScanAt == nil {
		t.Fatalf("lost profile or calendar: %+v %v", stats, err)
	}
	audit, err := reopened.ListAuditEvents(ctx, 1)
	if err != nil || len(audit) != 1 || audit[0].Action != "set_check_profile" || audit[0].TargetID != "one" {
		t.Fatalf("missing audit: %+v %v", audit, err)
	}
	if err := reopened.MarkRootForRemoval(ctx, "one", "test"); err != nil {
		t.Fatal(err)
	}
	if err := reopened.SetCheckProfile(ctx, "one", "archive", nil, "test"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("saved on pending removal: %v", err)
	}
	if err := reopened.PurgeRemovedRoot(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	if err := reopened.RecordActivity(ctx, "one", at); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := reopened.db.QueryRow("SELECT COUNT(*) FROM root_checks WHERE root_id='one'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("orphaned checks: %d, %v", n, err)
	}
}

func TestFailedAndUnavailableChecks(t *testing.T) {
	ctx := t.Context()
	st := activityStore(t)
	at := time.Now().Truncate(time.Millisecond)
	if err := st.RecordCheck(ctx, "one", at, true, false); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"one", "two"} {
		if err := st.UpdateRootHealth(ctx, id, "degraded", nil, nil); err != nil {
			t.Fatal(err)
		}
		if err := st.RecordCheck(ctx, id, at.Add(15*time.Minute), false, false); err != nil {
			t.Fatal(err)
		}
	}
	list, err := st.ListChecks(ctx, at.Add(16*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"one", "two"} {
		if got := list[id]; got.NextCheckAt == nil || *got.NextCheckAt != at.Add(30*time.Minute).UnixMilli() {
			t.Fatalf("partial access must retry on the next interval: %+v", got)
		}
	}
	if list["one"].LastCheckedAt == nil || *list["one"].LastCheckedAt != at.UnixMilli() || list["two"].LastCheckedAt != nil {
		t.Fatalf("partial attempt was counted as success: %+v", list)
	}
	if err := st.UpdateRootHealth(ctx, "one", "offline", nil, nil); err != nil {
		t.Fatal(err)
	}
	if list, err := st.ListChecks(ctx, at); err != nil || list["one"].NextCheckAt != nil || list["two"].NextCheckAt == nil {
		t.Fatalf("offline status: %+v %v", list, err)
	}
	if err := st.SetIndexingPaused(ctx, true, "test"); err != nil {
		t.Fatal(err)
	}
	if list, err := st.ListChecks(ctx, at); err != nil || list["two"].NextCheckAt != nil {
		t.Fatalf("paused status: %+v %v", list, err)
	}
}

func TestAutomaticCheckIntervals(t *testing.T) {
	ctx := t.Context()
	st := activityStore(t)
	if err := st.SetCheckProfile(ctx, "one", "automatic", nil, "test"); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Truncate(time.Millisecond)
	want := func(elapsed time.Duration, minutes int, last time.Duration) {
		t.Helper()
		checks, err := st.ListChecks(ctx, at.Add(elapsed))
		got := checks["one"]
		if err != nil || got.IntervalMinutes != minutes || got.LastCheckedAt == nil ||
			*got.LastCheckedAt != at.Add(last).UnixMilli() || got.NextCheckAt == nil ||
			*got.NextCheckAt != at.Add(last+time.Duration(minutes)*time.Minute).UnixMilli() {
			t.Fatalf("after %v want %d minutes since %v: %+v, %v", elapsed, minutes, last, got, err)
		}
	}
	if err := st.RecordCheck(ctx, "one", at, true, false); err != nil {
		t.Fatal(err)
	}
	want(0, 15, 0)
	want(4*time.Hour, 60, 0)
	// A quiet full scan must not reset the inactivity timer.
	if err := st.RecordCheck(ctx, "one", at.Add(48*time.Hour), true, false); err != nil {
		t.Fatal(err)
	}
	want(72*time.Hour, 240, 48*time.Hour)
	const later = 73 * time.Hour
	if err := st.RecordCheck(ctx, "one", at.Add(later), true, true); err != nil {
		t.Fatal(err)
	}
	want(later, 15, later)
	if err := st.RecordActivity(ctx, "one", at.Add(later+time.Minute)); err != nil {
		t.Fatal(err)
	}
	want(later+time.Minute, 5, later)
	want(later+15*time.Minute, 15, later)
	want(later+4*time.Hour+time.Minute, 60, later)
	if events, err := st.ListAuditEvents(ctx, 20); err != nil || len(events) != 3 {
		t.Fatalf("worker activity should not change config: %+v %v", events, err)
	}
}

func TestExpectedMountSurvivesUpgrade(t *testing.T) {
	s := activityStore(t)
	ctx := t.Context()
	r, err := s.GetRoot(ctx, "one")
	if err != nil || r.MountIdentity == "" {
		t.Fatalf("new root lacks a device identity: %+v %v", r, err)
	}
	if _, err := s.db.Exec("UPDATE roots SET mount_identity=NULL WHERE root_id='one'"); err != nil {
		t.Fatal(err)
	}
	for _, attempt := range []struct{ mount, status string }{{"dev:original", "complete"}, {"dev:wrong", "failed"}} {
		id, err := s.StartScanRun(ctx, "one", "manual", attempt.mount)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.FinishScanRun(ctx, id, attempt.status, 0, 0, 0, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PrepareForStartup(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRoot(ctx, "one")
	if err != nil || got.MountIdentity != "dev:original" {
		t.Fatalf("unexpected migrated mount: %+v %v", got, err)
	}
}

func TestForgetMissingProtectsNewerInventory(t *testing.T) {
	s := activityStore(t)
	ctx := t.Context()
	f := FileRecord{RootID: "one", RelativePath: "draft.txt", AbsolutePath: "/fixture/draft.txt", Filename: "draft.txt", FileFamily: "text", SizeBytes: 20, StatSignature: "current"}
	if _, err := s.UpsertFileInventory(ctx, f, nil); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		sig  string
		at   int64
		want bool
	}{{"earlier", NowMs(), false}, {"current", 0, false}, {"current", NowMs(), true}} {
		removed, err := s.ForgetMissing(ctx, "one", "draft.txt", tt.sig, tt.at)
		if err != nil || removed != tt.want {
			t.Fatalf("%+v got %v %v", tt, removed, err)
		}
	}
}
