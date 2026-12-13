// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"errors"
	"maps"
	"testing"
	"time"
)

func modelRetryFixture(t *testing.T) (*Store, IndexJob, map[int64]ModelFailure) {
	t.Helper()
	s := activityStore(t)
	addActivityFile(t, s, "one", "scan.txt", "1")
	failures := make(map[int64]ModelFailure)
	for _, name := range []string{"first", "second"} {
		p, err := s.UpsertModelProfile(t.Context(), ModelProfile{
			ProfileID: name, ModelID: name, Role: "summarizer",
			Endpoint: "http://example.invalid", Adapter: "openai_chat", Approved: true,
		}, "test")
		if err != nil {
			t.Fatal(err)
		}
		if name == "first" {
			failures[p.ProfileRowID] = ModelFailure{Attempts: 1, Code: "model_rejected"}
		} else {
			failures[p.ProfileRowID] = ModelFailure{Attempts: 1, Code: "model_rate_limit", RetryAt: NowMs() + 60000}
		}
	}
	return s, leaseModelJob(t, s), failures
}

func leaseModelJob(t *testing.T, s *Store) IndexJob {
	t.Helper()
	jobs, err := s.LeaseJobs(t.Context(), "refresh_file", 1, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("lease: %+v, %v", jobs, err)
	}
	return jobs[0]
}

func checkModelFailures(t *testing.T, s *Store, id int64, want map[int64]ModelFailure) {
	t.Helper()
	got, err := s.ModelFailures(t.Context(), id)
	if err != nil || got == nil || !maps.Equal(got, want) {
		t.Fatalf("job %d failures: got %+v, %v, want %+v", id, got, err, want)
	}
}

func TestModelRetryPersistenceAndLeases(t *testing.T) {
	ctx := t.Context()
	s, job, failures := modelRetryFixture(t)
	checkModelFailures(t, s, job.JobID, nil)
	if err := s.FailModelJob(ctx, job, "model_rate_limit", failures[2].RetryAt, failures); err != nil {
		t.Fatal(err)
	}
	checkModelFailures(t, s, job.JobID, failures)
	if jobs, err := s.LeaseJobs(ctx, "refresh_file", 1, time.Minute); err != nil || len(jobs) > 0 {
		t.Fatal("leased delayed job", jobs, err)
	}
	// A user's early retry advances pending waits, but preserves attempts
	// and never resends the same input to a permanently rejected profile.
	if err := s.RetryJob(ctx, job.JobID); err != nil {
		t.Fatal(err)
	}
	second := leaseModelJob(t, s)
	f := failures[2]
	f.RetryAt = second.RunAfter
	failures[2] = f
	checkModelFailures(t, s, job.JobID, failures)

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(s.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.PrepareForStartup(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateRootHealth(ctx, "one", "ready", nil, nil); err != nil {
		t.Fatal(err)
	}
	resumed := leaseModelJob(t, s)
	if resumed.Attempts != 2 || resumed.JobID != job.JobID {
		t.Fatalf("restart charged an extra attempt: %+v", resumed)
	}
	if err := s.FailModelJob(ctx, second, "model_rejected", 0, nil); !errors.Is(err, ErrRevisionConflict) {
		t.Fatal("stale worker released current lease", err)
	}
	if _, err := s.db.Exec("UPDATE index_jobs SET lease_expires_at=1 WHERE job_id=?", job.JobID); err != nil {
		t.Fatal(err)
	}
	if err := s.FailModelJob(ctx, resumed, "model_rejected", 0, nil); !errors.Is(err, ErrRevisionConflict) {
		t.Fatal("expired lease accepted", err)
	}
	if err := s.RecoverExpiredLeases(ctx); err != nil {
		t.Fatal(err)
	}
	current := leaseModelJob(t, s)
	checkModelFailures(t, s, job.JobID, failures)
	// A persistence error must roll back the queue transition as well.
	if err := s.FailModelJob(ctx, current, "model_timeout", NowMs(), map[int64]ModelFailure{
		9999: {Attempts: 1, Code: "model_timeout"},
	}); err == nil {
		t.Fatal("invalid profile accepted")
	}
	checkModelFailures(t, s, job.JobID, failures)
	if err := s.CompleteJob(ctx, current.JobID, current.LeaseToken); err != nil {
		t.Fatal(err)
	}
	checkModelFailures(t, s, job.JobID, nil)
}

func TestModelRetryBudgetAndCleanup(t *testing.T) {
	ctx := t.Context()
	s, j, failures := modelRetryFixture(t)
	for range 6 {
		if err := s.FailModelJob(ctx, j, "model_timeout", NowMs(), failures); err != nil {
			t.Fatal(err)
		}
		j = leaseModelJob(t, s)
	}
	if j.Attempts != 7 {
		t.Fatal("aggregate cap applied across providers", j)
	}
	delete(failures, 1)
	failures[2] = ModelFailure{Attempts: 2, Code: "model_timeout", RetryAt: NowMs()}
	if err := s.FailModelJob(ctx, j, "model_timeout", NowMs(), failures); err != nil {
		t.Fatal(err)
	}
	checkModelFailures(t, s, j.JobID, failures)
	j = leaseModelJob(t, s)
	if err := s.FailModelJob(ctx, j, "model_rejected", 0, failures); err != nil {
		t.Fatal(err)
	}
	checkModelFailures(t, s, j.JobID, nil)
	page, err := s.GetActivity(ctx, "dead", "one", "model_rejected", 1, 0)
	if err != nil || page.Total != 1 {
		t.Fatal(page, err)
	}
	if err := s.RetryJob(ctx, j.JobID); err != nil {
		t.Fatal(err)
	}
	j = leaseModelJob(t, s)
	if err := s.FailModelJob(ctx, j, "model_timeout", NowMs()+60000, failures); err != nil {
		t.Fatal(err)
	}
	if err := s.CancelJob(ctx, j.JobID); err != nil {
		t.Fatal(err)
	}
	checkModelFailures(t, s, j.JobID, nil)
	if err := s.RetryJob(ctx, j.JobID); err != nil {
		t.Fatal(err)
	}
	j = leaseModelJob(t, s)
	if err := s.FailModelJob(ctx, j, "model_timeout", NowMs()+60000, failures); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("DELETE FROM index_jobs WHERE job_id=?", j.JobID); err != nil {
		t.Fatal(err)
	}
	checkModelFailures(t, s, j.JobID, nil)
}

func TestModelRetryExplicitRefreshIsIndependent(t *testing.T) {
	ctx := t.Context()
	s, first, failures := modelRetryFixture(t)
	refresh := func() {
		t.Helper()
		if err := s.EnqueueJob(ctx, first.FileRowID, first.FileRevision, "refresh_file", "label_selected:p1:manual"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.FailModelJob(ctx, first, "model_rate_limit", failures[2].RetryAt, failures); err != nil {
		t.Fatal(err)
	}
	refresh()
	manual := leaseModelJob(t, s)
	checkModelFailures(t, s, manual.JobID, nil)
	if err := s.FailModelJob(ctx, manual, "model_rate_limit", failures[2].RetryAt, failures); err != nil {
		t.Fatal(err)
	}
	refresh()
	reset := leaseModelJob(t, s)
	if reset.JobID != manual.JobID || reset.Attempts != 1 {
		t.Fatal("manual refresh did not reset the requested job", reset)
	}
	checkModelFailures(t, s, reset.JobID, nil)
	checkModelFailures(t, s, first.JobID, failures)
}
