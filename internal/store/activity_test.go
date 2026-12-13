// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"path/filepath"
	"testing"
	"time"
)

func activityStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for _, id := range []string{"one", "two"} {
		if _, err := st.AddRoot(t.Context(), id, t.TempDir(), id, "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func addActivityFile(t *testing.T, st *Store, root, path, sig string) UpsertFileResult {
	t.Helper()
	ctx := t.Context()
	r, err := st.GetRoot(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	f, err := st.UpsertFileInventory(ctx, FileRecord{
		RootID: root, FileFamily: "text", SizeBytes: 32, RelativePath: path, Filename: filepath.Base(path),
		AbsolutePath: filepath.Join(r.AbsolutePath, path), StatSignature: sig,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.EnqueueJob(ctx, f.FileRowID, f.FileRevision, "refresh_file", "extract_titles:p1"); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestPausedLeaseAndInterruptedScans(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	addActivityFile(t, st, "one", "file.txt", "1")
	if _, err := st.StartScanRun(ctx, "one", "manual", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.SetIndexingPaused(ctx, true, "test"); err != nil {
		t.Fatal(err)
	}
	if jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute); err != nil || len(jobs) != 0 {
		t.Fatalf("paused queue granted a lease: %+v, %v", jobs, err)
	}
	if err := st.PrepareForStartup(ctx); err != nil {
		t.Fatal(err)
	}
	scan, err := st.LatestScanRun(ctx, "one")
	if err != nil || scan == nil || scan.Status != "interrupted" || scan.FinishedAt == nil || scan.ErrorCode != "daemon_restarted" {
		t.Fatalf("expected interrupted scan after restart: %+v, %v", scan, err)
	}
}

func TestJobVisibilityFollowsCurrentPolicy(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	addActivityFile(t, st, "one", "temp/_private.txt", "1")
	addActivityFile(t, st, "one", "temp-more/keep.txt", "1")
	addActivityFile(t, st, "one", "other/hidden.txt", "1")
	addActivityFile(t, st, "two", "removed.txt", "1")
	if _, err := st.AddExclusion(ctx, "one", "temp", "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetCurationOverride(ctx, "one", "other", true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkRootForRemoval(ctx, "two", "test"); err != nil {
		t.Fatal(err)
	}
	qs, err := st.GetQueueStats(ctx)
	if err != nil || qs.Queued != 1 {
		t.Fatalf("incorrect visible queue: %+v, %v", qs, err)
	}
	jobs, err := st.LeaseJobs(ctx, "", 10, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("leased hidden jobs: %+v, %v", jobs, err)
	}
	f, err := st.GetFileByRowID(ctx, jobs[0].FileRowID)
	if err != nil || f.RelativePath != "temp-more/keep.txt" {
		t.Fatalf("wrong job leased: %+v, %v", f, err)
	}
}

func TestDelayedRetryBackoffAndCancellation(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	f := addActivityFile(t, st, "one", "report.txt", "1")
	get := func(state string) ActivityJob {
		t.Helper()
		page, err := st.GetActivity(ctx, state, "one", "", 5, 0)
		if err != nil || page.Total != 1 || len(page.Jobs) != 1 || page.Jobs[0].FileID != f.FileID {
			t.Fatalf("bad %s page: %+v, %v", state, page, err)
		}
		return page.Jobs[0]
	}
	id := get("active").JobID
	for attempt := 1; attempt <= 5; attempt++ {
		jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute)
		if err != nil || len(jobs) != 1 || jobs[0].Attempts != attempt {
			t.Fatalf("lease %d: %+v, %v", attempt, jobs, err)
		}
		if err := st.CancelJob(ctx, id); err != ErrJobUnavailable {
			t.Fatalf("cancelled a running job: %v", err)
		}
		if err := st.FailJob(ctx, id, jobs[0].LeaseToken, "open_failed", false, 30*time.Second); err != nil {
			t.Fatal(err)
		}
		if attempt < 5 {
			j := get("queued")
			if j.BlockedReason != "retry" || j.ErrorCode != "open_failed" || j.RunAfter-j.UpdatedAt != 30000<<(attempt-1) {
				t.Fatalf("wrong retry delay after attempt %d: %+v", attempt, j)
			}
		} else if j := get("dead"); j.Attempts != 5 || j.ErrorCode != "open_failed" {
			t.Fatalf("failure missing: %+v", j)
		}
		if err := st.RetryJob(ctx, id); err != nil {
			t.Fatal(err)
		}
		if err := st.RetryJob(ctx, id); err != ErrJobUnavailable {
			t.Fatalf("duplicate retry should conflict: %v", err)
		}
	}
	if j := get("queued"); j.Attempts != 0 || j.ErrorCode != "" {
		t.Fatalf("dead job retry did not reset budget: %+v", j)
	}
	if err := st.CancelJob(ctx, id); err != nil {
		t.Fatal(err)
	}
	// A rescan and bulk retry must respect explicit cancellation.
	addActivityFile(t, st, "one", "report.txt", "1")
	if n, err := st.RetryDeadJobs(ctx); err != nil || n != 0 {
		t.Fatalf("bulk retry picked up a cancellation: %d, %v", n, err)
	}
	if j := get("cancelled"); j.State != "cancelled" || j.ErrorCode != "" {
		t.Fatalf("cancellation lost: %+v", j)
	}
	if err := st.RetryJob(ctx, id); err != nil {
		t.Fatal(err)
	}
	if j := get("active"); j.State != "queued" {
		t.Fatalf("cancellation not undone: %+v", j)
	}
	if err := st.CancelJob(ctx, id); err != nil {
		t.Fatal(err)
	}
	addActivityFile(t, st, "one", "report.txt", "2")
	if err := st.RetryJob(ctx, id); err != ErrJobUnavailable {
		t.Fatalf("revived an obsolete revision: %v", err)
	}
	if j := get("all"); j.JobID == id || j.State != "queued" {
		t.Fatalf("obsolete revision visible: %+v", j)
	}
}

func TestActivitySnapshotAndExclusions(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	addActivityFile(t, st, "one", "Archive/private.txt", "1")
	addActivityFile(t, st, "one", "hello.txt", "1")
	addActivityFile(t, st, "two", "other.txt", "1")
	if _, err := st.StartScanRun(ctx, "one", "startup", "dev:private"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.StartScanRun(ctx, "two", "scheduled", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateRootHealth(ctx, "two", "offline", nil, nil); err != nil {
		t.Fatal(err)
	}
	jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("lease: %+v, %v", jobs, err)
	}
	leased := jobs[0]
	first, err := st.GetActivity(ctx, "", "one", "", 1, 0)
	if err != nil || first.Total != 2 || len(first.Jobs) != 1 || first.Jobs[0].JobID != leased.JobID ||
		len(first.Scans) != 1 || first.Scans[0].RootID != "one" || first.Scans[0].ObservedMountIdentity != "" {
		t.Fatalf("first page must include active lease and scoped scans: %+v, %v", first, err)
	}
	next, err := st.GetActivity(ctx, "active", "one", "", 1, 1)
	if err != nil || next.Total != 2 || len(next.Jobs) != 1 || next.Jobs[0].RelativePath != "hello.txt" {
		t.Fatalf("bad second page: %+v, %v", next, err)
	}
	offline, err := st.GetActivity(ctx, "queued", "two", "", 2, 0)
	if err != nil || len(offline.Jobs) != 1 || offline.Jobs[0].BlockedReason != "offline" {
		t.Fatalf("offline job missing: %+v, %v", offline, err)
	}
	if err := st.FailJob(ctx, leased.JobID, leased.LeaseToken, "extract_failed", true, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddExclusion(ctx, "one", "Archive", "test"); err != nil {
		t.Fatal(err)
	}
	if n, err := st.RetryDeadJobs(ctx); err != nil || n != 0 {
		t.Fatalf("bulk retry included excluded path: %d, %v", n, err)
	}
	if err := st.RetryJob(ctx, leased.JobID); err != ErrJobUnavailable {
		t.Fatalf("excluded job must be unavailable: %v", err)
	}
	if err := st.SetIndexingPaused(ctx, true, "test"); err != nil {
		t.Fatal(err)
	}
	left, err := st.GetActivity(ctx, "all", "one", "", 2, 0)
	if err != nil || left.Total != 1 || len(left.Jobs) != 1 || left.Jobs[0].BlockedReason != "paused" {
		t.Fatalf("paused queue includes excluded path: %+v, %v", left, err)
	}
}

func TestExplicitRefreshRepeatsOnlyOnDemand(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	f := addActivityFile(t, st, "one", "report.txt", "1")
	manual := func() error {
		return st.EnqueueJob(ctx, f.FileRowID, f.FileRevision, "refresh_file", "extract_titles:manual")
	}
	if err := manual(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("lease: %+v, %v", jobs, err)
		}
		if err := st.CompleteJob(ctx, jobs[0].JobID, jobs[0].LeaseToken); err != nil {
			t.Fatal(err)
		}
	}
	addActivityFile(t, st, "one", "report.txt", "1")
	if err := manual(); err != nil {
		t.Fatal(err)
	}
	if err := manual(); err != ErrJobUnavailable {
		t.Fatalf("duplicate request did not conflict: %v", err)
	}
	q, err := st.GetQueueStats(ctx)
	if err != nil || q.Done != 1 || q.Queued != 1 {
		t.Fatalf("only the explicit manual refresh should repeat: %+v, %v", q, err)
	}
}

func TestFilteredRetryMatchesActivity(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	for i, root := range []string{"one", "two", "one"} {
		addActivityFile(t, st, root, []string{"first", "second", "third"}[i], "v1")
		jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("lease: %v %+v", err, jobs)
		}
		if err := st.FailJob(ctx, jobs[0].JobID, jobs[0].LeaseToken, []string{"extract_timeout", "extract_timeout", "extract_failed"}[i], true, 0); err != nil {
			t.Fatal(err)
		}
	}
	page, err := st.GetActivity(ctx, "dead", "one", "extract_timeout", 10, 0)
	if err != nil || page.Total != 1 || page.Failures["extract_timeout"] != 1 || page.Failures["extract_failed"] != 1 {
		t.Fatalf("wrong scope: %+v %v", page, err)
	}
	if n, err := st.RetryFailures(ctx, "one", "extract_timeout"); err != nil || n != 1 {
		t.Fatalf("retry: %d %v", n, err)
	}
	jobs, err := st.GetActivity(ctx, "queued", "", "", 10, 0)
	if err != nil || jobs.Total != 1 || jobs.Jobs[0].JobID != page.Jobs[0].JobID {
		t.Fatalf("wrong job: %+v %v", jobs, err)
	}
}
