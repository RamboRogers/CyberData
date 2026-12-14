// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestScheduleDispatchesOnlySelectedFolder(t *testing.T) {
	e, dir := testEngine(t)
	ctx := t.Context()
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.AddRoot(ctx, "other", t.TempDir(), "Other", "", "test"); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.DeleteSchedule(ctx, "daily", "test"); err != nil {
		t.Fatal(err)
	}
	sc, err := e.Store.SaveSchedule(ctx, store.Schedule{Name: "Weekly", RootID: "r", Enabled: true,
		Days: []int{1}, Time: "08:30", Timezone: "UTC"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	due := time.UnixMilli(*sc.NextRunAt)
	e.checkSchedules(ctx, due)
	e.checkSchedules(ctx, due)
	deadline := time.Now().Add(5 * time.Second)
	for {
		run, err := e.Store.LatestScanRun(ctx, "r")
		if err != nil {
			t.Fatal(err)
		}
		if run != nil && run.Status == "complete" {
			if run.TriggerKind != "scheduled" || run.FilesSeen != 1 || run.ScanID != 1 {
				t.Fatalf("unexpected scheduled run: %+v", run)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("scheduled scan did not complete: %+v", run)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if other, err := e.Store.LatestScanRun(ctx, "other"); err != nil || other != nil {
		t.Fatalf("unexpected scan of other folder: %+v, %v", other, err)
	}
}
