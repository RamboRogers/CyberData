// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"testing"
	"time"
)

func TestProcessingCoverageAndUpgrade(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	for _, path := range []string{"folder/a.txt", "hidden/a.txt", "held.txt", "locked.pptx", "failed.png", "unknown.bin", "ready.txt", "fresh.txt"} {
		f := pdfDocument(t, st, "one", path)
		switch path {
		case "folder/a.txt":
			if err := st.SetCurationOverride(ctx, "one", "folder", true, "test"); err != nil {
				t.Fatal(err)
			}
		case "hidden/a.txt":
			if _, err := st.AddExclusion(ctx, "one", "hidden", "test"); err != nil {
				t.Fatal(err)
			}
		case "held.txt":
			if err := st.EnqueueJob(ctx, f.FileRowID, 1, "refresh_file", "extract_titles:manual"); err != nil {
				t.Fatal(err)
			}
			page, err := st.GetActivity(ctx, "queued", "one", "", 10, 0)
			if err != nil || len(page.Jobs) != 1 {
				t.Fatal(err)
			}
			if err := st.CancelJob(ctx, page.Jobs[0].JobID); err != nil {
				t.Fatal(err)
			}
		case "ready.txt":
			pdfPreview(t, st, f, "text", 10)
		case "locked.pptx", "failed.png":
			deadPDFJob(t, st, f, "extract_titles:p1", "extract_timeout")
		}
	}
	n, err := st.QueueMissingPreviews(ctx, "one", nil)
	if err != nil || n != 4 {
		t.Fatal("expected 4 missing eligible previews", n, err)
	}
	if n, err := st.QueueMissingPreviews(ctx, "one", nil); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	for range 4 {
		jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute)
		if err != nil || len(jobs) != 1 {
			t.Fatal(err)
		}
		j := jobs[0]
		f, err := st.GetFileByRowID(ctx, j.FileRowID)
		if err != nil {
			t.Fatal(err)
		}
		switch f.Filename {
		case "locked.pptx":
			err = st.SkipPreview(ctx, j, f.FileID, "encrypted")
		case "unknown.bin":
			err = st.SkipPreview(ctx, j, f.FileID, "unsupported")
		case "fresh.txt", "failed.png":
			err = st.SaveJobPreview(ctx, j, f.FileID, SampleRecord{Method: "text", SampleHash: "test", ExtractorVersion: "fixture", SampleText: "contents"}, nil, "ready", nil)
			if err == nil {
				err = st.CompleteJob(ctx, j.JobID, j.LeaseToken)
			}
		default:
			t.Fatal("unexpected work", f.Filename)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if n, err := st.QueueMissingPreviews(ctx, "one", nil); err != nil || n != 0 {
		t.Fatal("repeat", n, err)
	}
	if stats, err := st.GetQueueStats(ctx); err != nil || stats.Dead != 0 || stats.Queued != 0 {
		t.Fatal(stats, err)
	}
	counts, err := st.Processing(ctx)
	if err != nil || counts.Ready != 2 || counts.Encrypted != 1 || counts.Unsupported != 1 || counts.Metadata != 1 || counts.Excluded != 2 || counts.Pending != 0 || counts.Total != 5 {
		t.Fatal(counts, err)
	}
	skips, total, err := st.ProcessingSkips(ctx, 1, 0)
	if err != nil || total != 2 || len(skips) != 1 || skips[0].Reason != "encrypted" {
		t.Fatal(skips, total, err)
	}
}
