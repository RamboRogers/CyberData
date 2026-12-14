// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"testing"
	"time"
)

func TestTemporaryFilesRemovedBeforeStartup(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	for _, path := range []string{"office/~$notes.docx", "mail.download/draft.txt", "old.partial"} {
		// Seed a pre-upgrade row, including a queued job and retained text.
		f := addActivityFile(t, st, "one", "before-upgrade", "old")
		if _, err := st.db.Exec("UPDATE files SET relative_path=? WHERE file_rowid=?", path, f.FileRowID); err != nil {
			t.Fatal(err)
		}
		if err := st.SaveSampleAndFacts(ctx, f.FileRowID, 1, SampleRecord{
			Method: "text", SampleText: "temporarymarker", SampleHash: "fixture", ExtractorVersion: "old",
		}, nil, "ready"); err != nil {
			t.Fatal(err)
		}
		ref, err := st.UpsertFileInventory(ctx, FileRecord{RootID: "two", RelativePath: path, SizeBytes: 1}, nil)
		if err != nil || ref.FileRowID != 0 {
			t.Fatal("temporary inventory write", ref, err)
		}
	}
	kept := addActivityFile(t, st, "one", "office/notes.docx", "current")
	if err := st.SetIndexingPaused(ctx, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateRootHealth(ctx, "one", "offline", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.PrepareForStartup(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetFileByID(ctx, kept.FileID); err != nil {
		t.Fatal("original removed", err)
	}
	for table, want := range map[string]int{"files": 1, "files_fts": 1, "index_jobs": 1, "samples": 0} {
		var n int
		if err := st.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil || n != want {
			t.Errorf("%s: %d, expected %d (%v)", table, n, want, err)
		}
	}
}

func TestDocumentPreviewUpgradeRunsOnce(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	for _, path := range []string{"drawing.svg", "icon.svgz", "show.ppsx", "normal.docx", "locked.dotm", "names/map.svg", "cancelled.svg"} {
		f := mediaFile(t, st, path)
		if err := st.EnqueueJob(ctx, f.FileRowID, 1, "refresh_file", "portable-v1:local"); err != nil {
			t.Fatal(err)
		}
		if path == "cancelled.svg" {
			page, err := st.GetActivity(ctx, "queued", "one", "", 10, 0)
			if err != nil || len(page.Jobs) != 1 {
				t.Fatal(page, err)
			}
			if err := st.CancelJob(ctx, page.Jobs[0].JobID); err != nil {
				t.Fatal(err)
			}
			continue
		}
		jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute)
		if err != nil || len(jobs) != 1 {
			t.Fatal(jobs, err)
		}
		j := jobs[0]
		switch path {
		case "icon.svgz":
			err = st.SkipPreview(ctx, j, f.FileID, "unsupported")
		case "locked.dotm":
			err = st.SkipPreview(ctx, j, f.FileID, "encrypted")
		default:
			method := "svg_labels"
			if path == "show.ppsx" {
				method = "zip_directory"
			} else if path == "normal.docx" {
				method = "docx_blocks"
			}
			pdfPreview(t, st, f, method, 10)
			err = st.CompleteJob(ctx, j.JobID, j.LeaseToken)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetCurationOverride(ctx, "one", "names", true, "test"); err != nil {
		t.Fatal(err)
	}
	restart := func(want int) {
		t.Helper()
		if err := st.PrepareForStartup(ctx); err != nil {
			t.Fatal(err)
		}
		if err := st.UpdateRootHealth(ctx, "one", "ready", nil, nil); err != nil {
			t.Fatal(err)
		}
		if n, err := st.QueueMissingPreviews(ctx, "one", nil); err != nil || n != want {
			t.Fatalf("queued %d, want %d: %v", n, want, err)
		}
	}
	restart(3)
	jobs, err := st.LeaseJobs(ctx, "refresh_file", 10, time.Minute)
	if err != nil || len(jobs) != 3 {
		t.Fatal(jobs, err)
	}
	for _, j := range jobs {
		f, err := st.GetFileByRowID(ctx, j.FileRowID)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"drawing.svg": "image", "icon.svgz": "image", "show.ppsx": "presentation"}
		if f.FileFamily != want[f.RelativePath] || f.FileRevision != 1 || (f.FileFamily == "image" && f.MimeType != "image/svg+xml") {
			t.Fatal("unexpected refresh", f)
		}
		if err := st.SkipPreview(ctx, j, f.FileID, "unsupported"); err != nil {
			t.Fatal(err)
		}
	}
	restart(0)
}
