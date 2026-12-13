// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPausedStartupAndRecovery(t *testing.T) {
	e, dir := testEngine(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer func() { cancel(); e.Wait(2 * time.Second) }()
	if err := e.Store.SetIndexingPaused(ctx, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "before.txt"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := e.ScanRoot(ctx, "r", "manual"); err != nil {
		t.Fatal(err)
	}
	if files, err := e.Store.ListFilesInRoot(ctx, "r"); err != nil || len(files) != 0 {
		t.Fatalf("paused scan read the directory: %d, %v", len(files), err)
	}
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.SetPaused(ctx, false, 0); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := e.Store.GetRoot(ctx, "r")
		if err != nil {
			t.Fatal(err)
		}
		files, err := e.Store.ListFilesInRoot(ctx, "r")
		if err != nil {
			t.Fatal(err)
		}
		if r.LastCompleteScanAt != nil && r.Health == "ready" && len(files) == 1 && e.ActiveScans() == 0 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("resume did not reconcile folder")
}

func TestOfflineScanKeepsInventoryAndRecordsAttempt(t *testing.T) {
	e, dir := testEngine(t)
	ctx := t.Context()
	addFile(t, e, dir, "saved.txt", "kept")
	if err := os.Rename(dir, dir+".gone"); err != nil {
		t.Fatal(err)
	}
	if err := e.ScanRoot(ctx, "r", "manual"); err == nil {
		t.Fatal("missing folder should fail")
	}
	scan, err := e.Store.LatestScanRun(ctx, "r")
	if err != nil || scan == nil || scan.Status != "failed" || scan.ErrorCode != "root_unreadable" {
		t.Fatalf("missing scan history: %+v, %v", scan, err)
	}
	if err := os.Rename(dir+".gone", dir); err != nil {
		t.Fatal(err)
	}
	if err := e.ScanRoot(ctx, "r", "recovery"); err != nil {
		t.Fatal(err)
	}
	files, err := e.Store.ListFilesInRoot(ctx, "r")
	if err != nil || len(files) != 1 || files[0].FileRevision != 1 {
		t.Fatalf("inventory not retained: %+v %v", files, err)
	}
}

func TestTimedPauseAndManualResume(t *testing.T) {
	e, _ := testEngine(t)
	ctx := t.Context()
	if err := e.SetPaused(ctx, true, time.Hour); err != nil {
		t.Fatal(err)
	}
	e.resumeIfDue(ctx)
	s, err := e.Store.GetSettings(ctx)
	if err != nil || !s.IndexingPaused || s.ResumeAt == nil || *s.ResumeAt <= time.Now().UnixMilli() {
		t.Fatalf("lost pause: %+v %v", s, err)
	}
	expired := time.Now().Add(-time.Minute).UnixMilli()
	if err := e.Store.SetPauseUntil(ctx, true, &expired, "test"); err != nil {
		t.Fatal(err)
	}
	e.resumeIfDue(ctx)
	s, err = e.Store.GetSettings(ctx)
	if err != nil || s.IndexingPaused || s.ResumeAt != nil || e.pendingScans[""] != "recovery" {
		t.Fatalf("missed timed resume: %+v %v", s, err)
	}
	rev := s.ConfigRevision
	if err := e.SetPaused(ctx, false, 0); err != nil {
		t.Fatal(err)
	}
	s, err = e.Store.GetSettings(ctx)
	if err != nil || s.ConfigRevision != rev {
		t.Fatal("resume must be idempotent")
	}
}

func TestStopScanKeepsPreviousInventory(t *testing.T) {
	e, dir := testEngine(t)
	ctx := t.Context()
	addFile(t, e, dir, "existing.txt", "old")
	for i := 0; i < 300; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("file-%03d.txt", i)), []byte("note"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	e.startScan(ctx, "r", "manual")
	for deadline := time.Now().Add(5 * time.Second); ; {
		scan, err := e.Store.LatestScanRun(ctx, "r")
		if err != nil {
			t.Fatal(err)
		}
		if scan != nil && scan.Status == "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("scan did not start")
		}
		time.Sleep(time.Millisecond)
	}
	if !e.StopScan("r") {
		t.Fatal("stop missed active scan")
	}
	e.Wait(3 * time.Second)
	scan, err := e.Store.LatestScanRun(ctx, "r")
	if err != nil || scan.Status != "interrupted" || scan.ErrorCode != "stopped" || scan.FilesDeleted != 0 {
		t.Fatalf("bad stopped scan: %+v %v", scan, err)
	}
	files, err := e.Store.ListFilesInRoot(ctx, "r")
	if err != nil || len(files) < 1 {
		t.Fatalf("lost inventory: %v", err)
	}
}
