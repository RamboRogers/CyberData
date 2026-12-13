// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"fmt"
	"testing"
	"time"
)

func TestLeaseSkipsBlockedRootsAndActiveFiles(t *testing.T) {
	ctx := t.Context()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, id := range []string{"waiting", "offline", "ok"} {
		r, err := st.AddRoot(ctx, id, t.TempDir(), id, "", "test")
		if err != nil {
			t.Fatal(err)
		}
		f, err := st.UpsertFileInventory(ctx, FileRecord{RootID: id, Filename: "a.txt", RelativePath: "a.txt", AbsolutePath: r.AbsolutePath + "/a.txt", FileFamily: "text", SizeBytes: 32, StatSignature: "1"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, pipe := range []string{"label_selected:p1", "extract_titles:p1"} {
			if err := st.EnqueueJob(ctx, f.FileRowID, f.FileRevision, "refresh_file", pipe); err != nil {
				t.Fatal(err)
			}
		}
	}
	for id, health := range map[string]string{"waiting": "unknown", "offline": "offline"} {
		if err := st.UpdateRootHealth(ctx, id, health, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	lease := func(want int) []IndexJob {
		t.Helper()
		jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute)
		if err != nil || len(jobs) != want {
			t.Fatalf("wanted %d, got %+v, %v", want, jobs, err)
		}
		return jobs
	}
	job := lease(1)[0]
	f, err := st.GetFileByRowID(ctx, job.FileRowID)
	if err != nil || f.RootID != "ok" {
		t.Fatalf("leased unavailable root: %+v, %v", f, err)
	}
	lease(0)
	if err := st.UpdateRootHealth(ctx, "waiting", "ready", nil, nil); err != nil {
		t.Fatal(err)
	}
	if j := lease(1)[0]; j.Attempts != 1 || j.FileRowID == job.FileRowID {
		t.Fatalf("did not resume waiting root: %+v", j)
	}
	if err := st.PrepareForStartup(ctx); err != nil {
		t.Fatal(err)
	}
	lease(0)
	q, err := st.GetQueueStats(ctx)
	if err != nil || q.Leased != 0 || q.Queued != 6 {
		t.Fatalf("restart lost pending work: %+v %v", q, err)
	}
	if err := st.UpdateRootHealth(ctx, "ok", "ready", nil, nil); err != nil {
		t.Fatal(err)
	}
	resumed := lease(1)[0]
	if resumed.JobID != job.JobID || resumed.Attempts != 1 || resumed.LeaseToken == job.LeaseToken {
		t.Fatalf("abandoned lease not reclaimed: %+v", resumed)
	}
	if err := st.CompleteJob(ctx, job.JobID, job.LeaseToken); err != nil {
		t.Fatal(err)
	}
	q, err = st.GetQueueStats(ctx)
	if err != nil || q.Leased != 1 || q.Done != 0 {
		t.Fatalf("stale worker completed new lease: %+v %v", q, err)
	}
}

func TestBackfillSkipsPreviouslyAttemptedJobsBeforeLimit(t *testing.T) {
	ctx := t.Context()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r, err := st.AddRoot(ctx, "r", t.TempDir(), "test", "", "test")
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.UpsertModelProfile(ctx, ModelProfile{Role: "embeddings", ProfileID: "p", Adapter: "nemotron_v2", Endpoint: "http://example.invalid", ModelID: "test", Approved: true}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ActivateModelProfile(ctx, 0, "embeddings", p.ProfileRowID, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnsureEmbeddingGeneration(ctx, p.ProfileRowID, "fp1", 2, "fn1", "sum1", "q1"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRootModelGrant(ctx, "r", p.ProfileRowID, "names_metadata", "test"); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		name := fmt.Sprintf("file%d.txt", i)
		f, err := st.UpsertFileInventory(ctx, FileRecord{RootID: "r", Filename: name, RelativePath: name, AbsolutePath: r.AbsolutePath + "/" + name, FileFamily: "text", SizeBytes: 32, StatSignature: "1"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := st.EnqueueJob(ctx, f.FileRowID, f.FileRevision, "embed_filename", "gen:1"); err != nil {
				t.Fatal(err)
			}
			jobs, err := st.LeaseJobs(ctx, "embed_filename", 1, time.Minute)
			if err != nil || len(jobs) != 1 {
				t.Fatalf("lease: %v %+v", err, jobs)
			}
			if err := st.FailJob(ctx, jobs[0].JobID, jobs[0].LeaseToken, "invalid_vector", true, 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	files, err := st.FindUnembeddedFilenameFiles(ctx, 1, p.ProfileRowID, 1)
	if err != nil || len(files) != 1 || files[0].Filename != "file1.txt" {
		t.Fatalf("backfill stalled: %+v %v", files, err)
	}
}
