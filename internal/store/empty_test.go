// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"testing"
	"time"
)

func TestLegacyEmptyFilesCannotRunAndAreRemovedOnStartup(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	f := addActivityFile(t, st, "one", "empty.txt", "v1")
	if _, err := st.db.Exec("UPDATE files SET size_bytes=0 WHERE file_rowid=?", f.FileRowID); err != nil {
		t.Fatal(err)
	}
	if jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute); err != nil || len(jobs) != 0 {
		t.Fatalf("leased empty file, jobs=%+v, err=%v", jobs, err)
	}
	if err := st.EnqueueJob(ctx, f.FileRowID, 1, "embed_filename", "gen:1"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := st.db.QueryRow("SELECT COUNT(*) FROM index_jobs").Scan(&count); err != nil || count != 1 {
		t.Fatalf("new work for empty file, count=%d err=%v", count, err)
	}
	if err := st.PrepareForStartup(ctx); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"files", "files_fts", "index_jobs"} {
		if err := st.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("empty records retained in %s: %d %v", table, count, err)
		}
	}
}

func TestEmptyInventoryDirectWrite(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	f, err := st.UpsertFileInventory(ctx, FileRecord{RootID: "one", Filename: "empty.pdf", RelativePath: "empty.pdf", FileFamily: "pdf", AbsolutePath: "/fixture/empty.pdf", StatSignature: "empty"}, nil)
	if err != nil || f.FileRowID != 0 || f.Changed || f.IsNew {
		t.Fatalf("empty file indexed: %+v %v", f, err)
	}
}

func TestLateTruncationCannotRemoveReplacement(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	old := addActivityFile(t, st, "one", "work.txt", "first")
	current := addActivityFile(t, st, "one", "work.txt", "second")
	if err := st.DeleteFileRevision(ctx, old.FileID, old.FileRevision); err != nil {
		t.Fatal(err)
	}
	if rec, err := st.GetFileByID(ctx, current.FileID); err != nil || rec.FileRevision != current.FileRevision {
		t.Fatalf("discarded replacement %+v %v", rec, err)
	}
	if err := st.DeleteFileRevision(ctx, current.FileID, current.FileRevision); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetFileByID(ctx, current.FileID); err != ErrNotFound {
		t.Fatalf("retained truncated file: %v", err)
	}
}
