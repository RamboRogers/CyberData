// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func pdfDocument(t *testing.T, st *Store, root, name string) UpsertFileResult {
	t.Helper()
	f, err := st.UpsertFileInventory(t.Context(), FileRecord{
		RootID: root, FileFamily: "pdf", Extension: "pdf", SizeBytes: 128, RelativePath: name,
		AbsolutePath: filepath.Join(t.TempDir(), name), Filename: filepath.Base(name), StatSignature: "fixture",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func deadPDFJob(t *testing.T, st *Store, f UpsertFileResult, key, code string) int64 {
	t.Helper()
	res, err := st.db.ExecContext(t.Context(), `
		INSERT INTO index_jobs(file_rowid,file_revision,kind,pipeline_key,state,attempts,error_code,run_after,updated_at)
		VALUES(?,?,'refresh_file',?,'dead',3,?,0,0)`, f.FileRowID, f.FileRevision, key, code)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func pdfPreview(t *testing.T, st *Store, f UpsertFileResult, method string, tokens int) {
	t.Helper()
	if err := st.SaveSampleAndFacts(t.Context(), f.FileRowID, f.FileRevision, SampleRecord{
		Method: method, SampleTokens: &tokens, ExtractorVersion: "fixture", SampleHash: "fixture",
	}, nil, "metadata_only"); err != nil {
		t.Fatal(err)
	}
}

func TestPDFRepairScopeAndPause(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	for _, path := range []string{"skip/a.pdf", "names/b.pdf", "old.pdf", "retry.pdf", "cancelled.pdf", "active.pdf", "good.pdf", "ocr.pdf", "blank.pdf", "summary.pdf"} {
		f := pdfDocument(t, st, "one", path)
		switch path {
		case "old.pdf":
			pdfPreview(t, st, f, "pdf_text", 0)
		case "ocr.pdf":
			pdfPreview(t, st, f, "pdf_mixed", 52)
		case "blank.pdf":
			pdfPreview(t, st, f, "pdf_text_v2", 0)
		case "summary.pdf":
			deadPDFJob(t, st, f, "label_selected:p8", "summary_transient")
		case "good.pdf":
			pdfPreview(t, st, f, "pdf_text", 42)
			deadPDFJob(t, st, f, "extract_titles:p3", "extract_crash")
		case "cancelled.pdf", "active.pdf":
			pdfPreview(t, st, f, "pdf_text", 0)
			if err := st.EnqueueJob(ctx, f.FileRowID, f.FileRevision, "refresh_file", "extract_titles:p1"); err != nil {
				t.Fatal(err)
			}
			if path == "cancelled.pdf" {
				activity, err := st.GetActivity(ctx, "queued", "one", "", 10, 0)
				if err != nil || activity.Total != 1 {
					t.Fatal(err)
				}
				if err := st.CancelJob(ctx, activity.Jobs[0].JobID); err != nil {
					t.Fatal(err)
				}
			}
		default:
			deadPDFJob(t, st, f, "extract_titles:p1", "extract_timeout")
		}
	}
	disabled := pdfDocument(t, st, "two", "disabled.pdf")
	deadPDFJob(t, st, disabled, "extract_titles:p1", "extract_failed")
	if _, err := st.db.Exec("UPDATE roots SET enabled=0 WHERE root_id='two'"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddExclusion(ctx, "one", "skip", "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetCurationOverride(ctx, "one", "names", true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetIndexingPaused(ctx, true, "test"); err != nil {
		t.Fatal(err)
	}
	want := PDFStats{Total: 8, WithText: 2, LegacyOCR: 1, Failed: 2, Eligible: 2, Pending: 1}
	if got, err := st.PDFStats(ctx); err != nil || got != want {
		t.Fatalf("stats %+v, want %+v, %v", got, want, err)
	}
	for _, wantN := range []int64{2, 0} {
		if got, err := st.QueuePDFRepair(ctx); err != nil || got != wantN {
			t.Fatalf("queued %d, want %d, %v", got, wantN, err)
		}
	}
	if jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute); err != nil || len(jobs) != 0 {
		t.Fatal("pause bypassed")
	}
	want.Eligible, want.Pending, want.Failed = 0, 3, 1
	if got, err := st.PDFStats(ctx); err != nil || got != want {
		t.Fatalf("stats %+v, want %+v, %v", got, want, err)
	}
	if err := st.SetIndexingPaused(ctx, false, "test"); err != nil {
		t.Fatal(err)
	}
	jobs, err := st.LeaseJobs(ctx, "refresh_file", 10, time.Minute)
	if err != nil || len(jobs) != 3 {
		t.Fatalf("resume jobs %+v, %v", jobs, err)
	}
	for _, job := range jobs {
		f, err := st.GetFileByRowID(ctx, job.FileRowID)
		if err != nil {
			t.Fatal(err)
		}
		if f.Filename == "old.pdf" && job.PipelineKey != "extract_titles:pdf-refresh-v2" {
			t.Fatalf("wrong repair pipeline %s", job.PipelineKey)
		}
	}
	if activity, err := st.GetActivity(ctx, "dead", "", "", 10, 0); err != nil || activity.Total != 2 {
		t.Fatalf("other failures changed: %+v %v", activity, err)
	}
}

func TestPDFRepairDedupAndModelConsent(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	p, err := st.UpsertModelProfile(ctx, ModelProfile{Role: "summarizer", ProfileID: "pdf", Adapter: "openai_chat", Endpoint: "http://example.invalid", ModelID: "fixture", Approved: true}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ActivateModelProfile(ctx, 0, "summarizer", p.ProfileRowID, "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRootModelGrant(ctx, "one", p.ProfileRowID, "selected_content", "test"); err != nil {
		t.Fatal(err)
	}
	first := pdfDocument(t, st, "one", "both.pdf")
	label := deadPDFJob(t, st, first, "label_selected:p1", "extract_failed")
	deadPDFJob(t, st, first, "extract_titles:p1", "extract_crash")
	second := pdfDocument(t, st, "two", "revoked.pdf")
	deadPDFJob(t, st, second, "label_selected:p1", "extract_budget")
	third := pdfDocument(t, st, "one", "inactive.pdf")
	deadPDFJob(t, st, third, "label_selected:p2:manual", "extract_timeout")
	plain := deadPDFJob(t, st, third, "extract_titles:p2", "extract_timeout")
	if stats, err := st.PDFStats(ctx); err != nil || stats.Failed != 3 || stats.Eligible != 3 {
		t.Fatalf("duplicates in stats: %+v %v", stats, err)
	}
	if n, err := st.QueuePDFRepair(ctx); err != nil || n != 3 {
		t.Fatalf("repaired %d files, %v", n, err)
	}
	jobs, err := st.LeaseJobs(ctx, "refresh_file", 10, time.Minute)
	if err != nil || len(jobs) != 3 {
		t.Fatalf("unexpected jobs %+v %v", jobs, err)
	}
	for _, j := range jobs {
		switch j.FileRowID {
		case first.FileRowID:
			if j.JobID != label || j.PipelineKey != "label_selected:p1" {
				t.Fatal("lost permitted VLM task")
			}
		case second.FileRowID:
			if j.PipelineKey != "extract_titles:pdf-refresh-v2" {
				t.Fatal("revoked consent reactivated")
			}
		case third.FileRowID:
			if j.JobID != plain || j.PipelineKey != "extract_titles:p2" {
				t.Fatal("inactive profile reactivated")
			}
		default:
			t.Fatal("unexpected task")
		}
		if j.Attempts != 1 {
			t.Fatal("attempts not reset")
		}
	}
	if n, err := st.QueuePDFRepair(ctx); err != nil || n != 0 {
		t.Fatalf("requeued leased tasks %d %v", n, err)
	}
	if q, err := st.GetQueueStats(ctx); err != nil || q.Dead != 0 || q.Leased != 3 {
		t.Fatalf("remaining duplicate failures: %+v %v", q, err)
	}
}

func TestPDFRepairSkipsUnrelatedAndStaleWork(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	other := addActivityFile(t, st, "one", "old.docx", "one")
	deadPDFJob(t, st, other, "extract_titles:manual", "extract_timeout")
	stale := pdfDocument(t, st, "one", "stale.pdf")
	stale.FileRevision++
	deadPDFJob(t, st, stale, "extract_titles:p8", "extract_failed")
	empty := pdfDocument(t, st, "one", "empty.pdf")
	pdfPreview(t, st, empty, "pdf_text", 0)
	unsupported := pdfDocument(t, st, "one", "protected.pdf")
	pdfPreview(t, st, unsupported, "pdf_text", 0)
	if err := st.SetFileIndexState(ctx, unsupported.FileRowID, unsupported.FileRevision, "unsupported", nil); err != nil {
		t.Fatal(err)
	}
	offline := pdfDocument(t, st, "two", "offline.pdf")
	deadPDFJob(t, st, offline, "extract_titles:p4", "extract_budget")
	if err := st.UpdateRootHealth(ctx, "two", "offline", nil, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := st.PDFStats(ctx); err != nil || got != (PDFStats{Total: 3, Eligible: 1}) {
		t.Fatalf("stats %+v, %v", got, err)
	}
	if n, err := st.QueuePDFRepair(ctx); err != nil || n != 1 {
		t.Fatalf("repair count %d, %v", n, err)
	}
	if _, err := st.db.Exec("UPDATE index_jobs SET state='done' WHERE pipeline_key=?", pdfRepairKey); err != nil {
		t.Fatal(err)
	}
	if n, err := st.QueuePDFRepair(ctx); err != nil || n != 0 {
		t.Fatalf("did not honor completed repair %d, %v", n, err)
	}
}

func TestPDFRepairIncludesCompletedMissingPreview(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	missing := pdfDocument(t, st, "one", "lost.pdf")
	if err := st.EnqueueJob(ctx, missing.FileRowID, 1, "refresh_file", "extract_titles:p1"); err != nil {
		t.Fatal(err)
	}
	jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatal(err)
	}
	if err := st.CompleteJob(ctx, jobs[0].JobID, jobs[0].LeaseToken); err != nil {
		t.Fatal(err)
	}
	invalid := pdfDocument(t, st, "one", "broken.pdf")
	deadPDFJob(t, st, invalid, "extract_titles:p1", "pdf_unreadable")
	untouched := pdfDocument(t, st, "one", "uncurated.pdf")
	if stats, err := st.PDFStats(ctx); err != nil || stats.Failed != 1 || stats.Eligible != 1 {
		t.Fatalf("wrong repair grouping: %+v %v", stats, err)
	}
	if n, err := st.QueuePDFRepair(ctx); err != nil || n != 1 {
		t.Fatal("wrong count", n, err)
	}
	jobs, err = st.LeaseJobs(ctx, "refresh_file", 1, time.Minute)
	if err != nil || len(jobs) != 1 || jobs[0].FileRowID != missing.FileRowID || jobs[0].FileRowID == untouched.FileRowID {
		t.Fatal("wrong repair", jobs, err)
	}
}

func TestPDFReadersLeaveSlotsForOtherFormats(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	for _, name := range []string{"a.pdf", "b.pdf", "c.pdf"} {
		f := pdfDocument(t, st, "one", name)
		if err := st.EnqueueJob(ctx, f.FileRowID, 1, "refresh_file", "extract_titles:p1"); err != nil {
			t.Fatal(err)
		}
	}
	note := addActivityFile(t, st, "one", "note.txt", "v1")
	next := func() IndexJob {
		jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute)
		if err != nil || len(jobs) != 1 {
			t.Fatal("one job required", err)
		}
		return jobs[0]
	}
	first := next()
	_ = next()
	if next().FileRowID != note.FileRowID {
		t.Fatal("PDF backlog starved text")
	}
	if jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute); err != nil || len(jobs) != 0 {
		t.Fatal("third PDF should wait")
	}
	if err := st.CompleteJob(ctx, first.JobID, first.LeaseToken); err != nil {
		t.Fatal(err)
	}
	_ = next()
}

func activatePDFModel(t *testing.T, st *Store, modalities ...string) int64 {
	t.Helper()
	ctx := t.Context()
	p, err := st.UpsertModelProfile(ctx, ModelProfile{
		Role: "summarizer", Adapter: "openai_chat", Approved: true,
		ProfileID: "scanner", ModelID: "fixture", Endpoint: "http://localhost:8080",
		Options: map[string]any{"modalities": modalities},
	}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ActivateModelProfile(ctx, 0, p.Role, p.ProfileRowID, "test"); err != nil {
		t.Fatal(err)
	}
	return p.ProfileRowID
}

func TestVLMRefreshPinnedToProfileAndPermissions(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	for i, method := range []string{"pdf_ocr", "pdf_mixed", "pdf_vlm", "pdf_vlm_mixed", "pdf_text_v2"} {
		f := pdfDocument(t, st, "one", method+".pdf")
		pdfPreview(t, st, f, method, i+1)
	}
	partial := pdfDocument(t, st, "one", "partial.pdf")
	if err := st.SaveSampleAndFacts(ctx, partial.FileRowID, 1, SampleRecord{
		Method: "pdf_text_v2", SampleText: "Keep this footer", SampleHash: "old", ExtractorVersion: "old",
	}, map[string]any{"needs_vision": true}, "ready"); err != nil {
		t.Fatal(err)
	}
	unapproved := pdfDocument(t, st, "two", "private.pdf")
	pdfPreview(t, st, unapproved, "pdf_ocr", 18)

	textOnly := activatePDFModel(t, st, "text")
	if err := st.SetRootModelGrant(ctx, "one", textOnly, "selected_content", "test"); err != nil {
		t.Fatal(err)
	}
	if n, err := st.QueueVLMRefresh(ctx, textOnly); err != nil || n != 0 {
		t.Fatal("queued a text-only model", n, err)
	}
	vision := activatePDFModel(t, st, "text", "IMAGE")
	if n, err := st.QueueVLMRefresh(ctx, vision); err != nil || n != 0 {
		t.Fatal("inherited another model's permission", n, err)
	}
	if err := st.SetRootModelGrant(ctx, "one", vision, "selected_content", "test"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{0, -1, textOnly} {
		if n, err := st.QueueVLMRefresh(ctx, id); n != 0 || err != ErrRevisionConflict {
			t.Fatal("accepted stale profile", id, n, err)
		}
	}
	want := PDFStats{Total: 7, WithText: 7, VLM: 2, LegacyOCR: 3, VLMEligible: 3}
	if got, err := st.PDFStats(ctx); err != nil || got != want {
		t.Fatalf("wrong VLM stats %+v %v", got, err)
	}
	if err := st.SetIndexingPaused(ctx, true, "test"); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int64{3, 0} {
		if got, err := st.QueueVLMRefresh(ctx, vision); err != nil || got != n {
			t.Fatal("wrong VLM insert count", got, err)
		}
	}
	want.VLMEligible = 0
	want.Pending = 3
	if got, err := st.PDFStats(ctx); err != nil || got != want {
		t.Fatalf("wrong queued stats %+v %v", got, err)
	}
	if jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute); err != nil || len(jobs) != 0 {
		t.Fatal("pause bypassed")
	}
	if err := st.SetIndexingPaused(ctx, false, "test"); err != nil {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	for range 3 {
		jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute)
		if err != nil || len(jobs) != 1 {
			t.Fatal("missing replacement job", err)
		}
		j := jobs[0]
		if j.PipelineKey != fmt.Sprintf("pdf_vlm:p%d", vision) || j.FileRevision != 1 || j.FileRowID == unapproved.FileRowID || seen[j.FileRowID] {
			t.Fatal("unexpected VLM job", j)
		}
		seen[j.FileRowID] = true
		if err := st.FailJob(ctx, j.JobID, j.LeaseToken, "vlm_offline", true, 0); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := st.QueueVLMRefresh(ctx, vision); err != nil || n != 0 {
		t.Fatal("failed VLM jobs require explicit retry", n, err)
	}
	if n, err := st.QueuePDFRepair(ctx); err != nil || n != 0 {
		t.Fatal("normal repair requeued VLM work", n, err)
	}
	if hits, err := st.SearchLexical(ctx, "footer", SearchFilter{}, 5); err != nil || len(hits) != 1 || hits[0].FileRowID != partial.FileRowID {
		t.Fatal("previous preview unavailable", err)
	}
}

func TestVLMRefreshSkipsBlockedOrActiveFiles(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	id := activatePDFModel(t, st, "image")
	for _, root := range []string{"one", "two"} {
		if err := st.SetRootModelGrant(ctx, root, id, "selected_content", "test"); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"skip/a.pdf", "names/b.pdf", "cancelled.pdf", "active.pdf"} {
		f := pdfDocument(t, st, "one", path)
		pdfPreview(t, st, f, "pdf_ocr", 25)
		switch path {
		case "cancelled.pdf", "active.pdf":
			if err := st.EnqueueJob(ctx, f.FileRowID, 1, "refresh_file", "extract_titles:p1"); err != nil {
				t.Fatal(err)
			}
			if path == "cancelled.pdf" {
				a, err := st.GetActivity(ctx, "queued", "one", "", 1, 0)
				if err != nil || a.Total != 1 {
					t.Fatal("expected one queued job", err)
				}
				if err := st.CancelJob(ctx, a.Jobs[0].JobID); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	offline := pdfDocument(t, st, "two", "offline.pdf")
	pdfPreview(t, st, offline, "pdf_mixed", 18)
	if err := st.UpdateRootHealth(ctx, "two", "offline", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddExclusion(ctx, "one", "skip", "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetCurationOverride(ctx, "one", "names", true, "test"); err != nil {
		t.Fatal(err)
	}
	if n, err := st.QueueVLMRefresh(ctx, id); err != nil || n != 0 {
		t.Fatal("queued a blocked or busy PDF", n, err)
	}
	if jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute); err != nil || len(jobs) != 1 {
		t.Fatal("expected one active refresh", err)
	}
	if n, err := st.QueueVLMRefresh(ctx, id); err != nil || n != 0 {
		t.Fatal("queued a leased PDF", n, err)
	}
	if err := st.UpdateRootHealth(ctx, "two", "ready", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec("UPDATE model_profiles SET approved=0 WHERE profile_rowid=?", id); err != nil {
		t.Fatal(err)
	}
	if n, err := st.QueueVLMRefresh(ctx, id); err != nil || n != 0 {
		t.Fatal("queued an unapproved model", n, err)
	}
}

func TestVisionPreviewCommitChecksGrantAndLease(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	f := pdfDocument(t, st, "one", "scan.pdf")
	id := activatePDFModel(t, st, "image")
	if err := st.SetRootModelGrant(ctx, "one", id, "selected_content", "test"); err != nil {
		t.Fatal(err)
	}
	pdfPreview(t, st, f, "pdf_ocr", 3)
	if n, err := st.QueueVLMRefresh(ctx, id); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatal(err)
	}
	commit := func(j IndexJob) error {
		return st.SaveJobPreview(ctx, j, f.FileID, SampleRecord{Method: "pdf_vlm", SampleHash: "new", SampleText: "Register 84", ExtractorVersion: "fixture"},
			nil, "ready", &SummaryRecord{FileRowID: f.FileRowID, FileRevision: 1, ProfileRowID: id, ContentSummary: "Expense form", SummaryPromptVersion: "fixture", SummaryInputHash: "new",
				Generated: map[string]any{"keywords": []string{"taxable"}}})
	}
	bad := jobs[0]
	bad.LeaseToken = "obsolete"
	if err := commit(bad); err != ErrRevisionConflict {
		t.Fatal("stale lease", err)
	}
	if err := st.SetRootModelGrant(ctx, "one", id, "names_metadata", "test"); err != nil {
		t.Fatal(err)
	}
	if err := commit(jobs[0]); err != ErrRevisionConflict {
		t.Fatal("revoked grant", err)
	}
	sa, err := st.GetSampleByRowID(ctx, f.FileRowID, 1)
	if err != nil || sa.Method != "pdf_ocr" {
		t.Fatal("failed replacement changed original")
	}
	if err := st.SetRootModelGrant(ctx, "one", id, "selected_content", "test"); err != nil {
		t.Fatal(err)
	}
	if err := commit(jobs[0]); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"expense", "taxable", "Register"} {
		hits, err := st.SearchLexical(ctx, q, SearchFilter{}, 10)
		if err != nil || len(hits) != 1 {
			t.Fatal(q, err)
		}
	}
}
