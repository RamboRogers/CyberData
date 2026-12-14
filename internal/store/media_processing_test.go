// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mediaFile(t *testing.T, st *Store, name string) UpsertFileResult {
	t.Helper()
	ext := strings.TrimPrefix(filepath.Ext(name), ".")
	f, err := st.UpsertFileInventory(t.Context(), FileRecord{
		RootID: "one", RelativePath: name, Filename: filepath.Base(name),
		AbsolutePath: filepath.Join(t.TempDir(), name), Extension: ext,
		FileFamily: "other", SizeBytes: 100, StatSignature: "fixture",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestMediaMigrationScope(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	for _, path := range []string{"hidden/a.mkv", "names/b.mp4", "cancelled.mov", "encrypted.mp4", "failed.mkv", "old.mkv", "old.mp4", "old.heic", "photo.avif"} {
		f := mediaFile(t, st, path)
		switch path {
		case "cancelled.mov":
			if err := st.EnqueueJob(ctx, f.FileRowID, 1, "refresh_file", "portable-v1:local"); err != nil {
				t.Fatal(err)
			}
			page, err := st.GetActivity(ctx, "queued", "one", "", 10, 0)
			if err != nil || len(page.Jobs) != 1 {
				t.Fatal(err)
			}
			if err := st.CancelJob(ctx, page.Jobs[0].JobID); err != nil {
				t.Fatal(err)
			}
		case "encrypted.mp4":
			if err := st.SetFileIndexState(ctx, f.FileRowID, 1, "unsupported", map[string]any{"processing_reason": "encrypted"}); err != nil {
				t.Fatal(err)
			}
		case "failed.mkv":
			deadPDFJob(t, st, f, "media-v1:local", "extract_timeout")
		case "old.mkv", "old.mp4", "old.heic":
			if err := st.EnqueueJob(ctx, f.FileRowID, 1, "refresh_file", "portable-v1:local"); err != nil {
				t.Fatal(err)
			}
			jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute)
			if err != nil || len(jobs) != 1 {
				t.Fatal(err, jobs)
			}
			j := jobs[0]
			if path == "old.mp4" {
				pdfPreview(t, st, f, "mp4_metadata", 0)
				err = st.CompleteJob(ctx, j.JobID, j.LeaseToken)
			} else {
				err = st.SkipPreview(ctx, j, f.FileID, "unsupported")
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := st.AddExclusion(ctx, "one", "hidden", "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetCurationOverride(ctx, "one", "names", true, "test"); err != nil {
		t.Fatal(err)
	}
	if n, err := st.QueueMissingPreviews(ctx, "one", nil); err != nil || n != 4 {
		t.Fatal(n, err)
	}
	jobs, err := st.LeaseJobs(ctx, "refresh_file", 5, time.Minute)
	if err != nil || len(jobs) != 4 {
		t.Fatal(err, jobs)
	}
	for _, j := range jobs {
		f, err := st.GetFileByRowID(ctx, j.FileRowID)
		if err != nil || j.PipelineKey != "media-v1:local" {
			t.Fatal(j, err)
		}
		switch f.Filename {
		case "old.mp4", "old.heic", "photo.avif", "old.mkv":
			// Simulate a malformed container. A rescan must not keep trying it.
			if err := st.SkipPreview(ctx, j, f.FileID, "unsupported"); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("unexpected refresh", f.Filename)
		}
	}
	if n, err := st.QueuePreviews(ctx, "one", nil, nil, true); err != nil || n != 0 {
		t.Fatal("replayed media migration", n, err)
	}
}

func TestMediaVisionUpgrade(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	p, err := st.AddModelProfile(ctx, 0, ModelProfile{
		ProfileID: "vision", Role: "summarizer", Adapter: "openai_chat", Approved: true,
		Endpoint: "https://example.invalid", ModelID: "test", Options: map[string]any{"modalities": []string{"image"}},
	}, "primary", "test")
	if err != nil {
		t.Fatal(err)
	}
	grants := func(allow bool) {
		t.Helper()
		if err := st.SetActiveGrants(ctx, "one", p.ProfileRowID, allow, "test"); err != nil {
			t.Fatal(err)
		}
	}
	grants(false)
	labels := make(map[int64]bool)
	add := func(name, method, status string) UpsertFileResult {
		t.Helper()
		f := mediaFile(t, st, name)
		labels[f.FileRowID] = true
		if err := st.SaveSampleAndFacts(ctx, f.FileRowID, 1, SampleRecord{
			Method: method, ExtractorVersion: "media-v1", SampleHash: "fixture",
		}, map[string]any{"visual_status": status}, "metadata_only"); err != nil {
			t.Fatal(err)
		}
		return f
	}
	image := add("IMG_001.jpg", "image_metadata", "no_vision")
	video := add("VID_001.mkv", "matroska_metadata", "no_decoder")
	// Detected HEIC is authoritative even when a phone exports a .jpg name.
	heic := add("IMG_002.jpg", "image_metadata", "no_decoder")
	if err := st.SetFileIndexState(ctx, heic.FileRowID, 1, "metadata_only",
		map[string]any{"format": "heic", "visual_status": "no_decoder"}); err != nil {
		t.Fatal(err)
	}
	add("Holiday.mov", "mp4_metadata", "identified")
	add("dark.webm", "matroska_metadata", "unavailable")
	add("processed.mp4", "video_frames", "sampled")
	summarized := add("earlier.png", "image_metadata", "no_vision")
	if err := st.SaveSummary(ctx, SummaryRecord{FileRowID: summarized.FileRowID, FileRevision: 1,
		ProfileRowID: p.ProfileRowID, ContentSummary: "existing summary"}); err != nil {
		t.Fatal(err)
	}
	queue := func(rows []int64, decoder bool, want int) {
		t.Helper()
		if n, err := st.QueuePreviews(ctx, "one", labels, rows, decoder); err != nil || n != want {
			t.Fatalf("queued %d instead of %d: %v", n, want, err)
		}
	}
	finish := func(f UpsertFileResult) {
		t.Helper()
		jobs, err := st.LeaseJobs(ctx, "refresh_file", 10, time.Minute)
		if err != nil || len(jobs) != 1 || jobs[0].FileRowID != f.FileRowID ||
			jobs[0].PipelineKey != fmt.Sprintf("media-v1:p%d:vision", p.ProfileRowID) {
			t.Fatal(err, jobs)
		}
		if err := st.SetFileIndexState(ctx, f.FileRowID, 1, "ready", map[string]any{"visual_status": "sampled"}); err != nil {
			t.Fatal(err)
		}
		if err := st.CompleteJob(ctx, jobs[0].JobID, jobs[0].LeaseToken); err != nil {
			t.Fatal(err)
		}
	}
	queue(nil, true, 0)
	grants(true)
	// A .jpg discovery job may already have used the vision key before
	// learning that the container needs an external decoder.
	if err := st.EnqueueJob(ctx, heic.FileRowID, 1, "refresh_file", fmt.Sprintf("media-v1:p%d:vision", p.ProfileRowID)); err != nil {
		t.Fatal(err)
	}
	jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatal(err, jobs)
	}
	if err := st.CompleteJob(ctx, jobs[0].JobID, jobs[0].LeaseToken); err != nil {
		t.Fatal(err)
	}
	queue([]int64{video.FileRowID}, false, 0)
	queue(nil, false, 1)
	finish(image)
	queue(nil, false, 0)
	queue([]int64{heic.FileRowID}, true, 1)
	finish(heic)
	queue(nil, true, 1)
	finish(video)
	queue(nil, true, 0)
}

func TestExpandedMediaQueueAndLocalMetadataSummary(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	for _, name := range []string{"album/01.flac", "album/02.mp3", "album/03.opus", "album/04.wav", "clips/old.avi", "clips/bd.m2ts", "raw/IMG_0001.dng", "raw/IMG_0002.cr3"} {
		mediaFile(t, st, name)
	}
	n, err := st.QueuePreviews(ctx, "one", nil, nil, false)
	if err != nil || n != 8 {
		t.Fatalf("expected 8 expanded media jobs queued, got %d (%v)", n, err)
	}
	jobs, err := st.LeaseJobs(ctx, "refresh_file", 10, time.Minute)
	if err != nil || len(jobs) != 8 {
		t.Fatalf("expected 8 leased jobs, got %d (%v)", len(jobs), err)
	}
	for _, j := range jobs {
		if j.PipelineKey != "media-v1:local" {
			t.Fatalf("expected media-v1:local without vision model, got %q", j.PipelineKey)
		}
	}

	// Verify local metadata summary (ProfileRowID == 0 -> NULL) persists and is searchable via FTS aliases
	f := mediaFile(t, st, "music/test.flac")
	if err := st.SaveSampleAndFacts(ctx, f.FileRowID, 1, SampleRecord{
		Method: "audio_metadata", ExtractorVersion: "media-v1", SampleHash: "h1", DetectedMIME: "audio/flac",
	}, map[string]any{
		"format": "FLAC", "title": "Autumn Leaves", "artist": "Bill Evans",
		"album_artist": "Bill Evans Trio", "codecs": []string{"flac"},
		"width": 3840, "height": 2160, "lens_model": "Summilux 50mm",
	}, "ready"); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSummary(ctx, SummaryRecord{
		FileRowID:            f.FileRowID,
		FileRevision:         1,
		ProfileRowID:         0,
		SummaryPromptVersion: "media-metadata-v1",
		SummaryInputHash:     "h1",
		ContentSummary:       "FLAC audio: \"Autumn Leaves\" by Bill Evans.",
	}); err != nil {
		t.Fatal(err)
	}
	det, err := st.GetFileDetail(ctx, f.FileID, nil)
	if err != nil || det.Summary == nil || det.Summary.SummaryModel != "local-metadata" || det.Summary.ProfileRowID != 0 {
		t.Fatalf("unexpected local summary detail: %+v %v", det, err)
	}
	for _, q := range []string{"Bill Evans Trio", "lossless", "4k", "Summilux"} {
		hits, err := st.SearchLexical(ctx, q, SearchFilter{RootID: "one"}, 5)
		if err != nil || len(hits) != 1 || hits[0].FileID != f.FileID {
			t.Fatalf("expected FTS hit for %q, got %+v (%v)", q, hits, err)
		}
	}
}

func TestJPEGUpgradeRetriesBudgetFailuresOnce(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	// Version 2 already ran the temporary-file and document migration.
	if _, err := st.db.Exec("PRAGMA user_version=2"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"old.jpg", "new.jpeg", "names/keep.jpg", "skip/keep.jpg", "cancelled.jpg", "other.png", "timeout.jpg"} {
		f := mediaFile(t, st, name)
		key, code := "portable-v1:p42:vision", "extract_budget"
		switch name {
		case "new.jpeg":
			key = "media-v1:local"
		case "timeout.jpg":
			code = "extract_timeout"
		case "cancelled.jpg":
			if err := st.EnqueueJob(ctx, f.FileRowID, 1, "refresh_file", "media-v1:local"); err != nil {
				t.Fatal(err)
			}
			page, err := st.GetActivity(ctx, "queued", "one", "", 10, 0)
			if err != nil || len(page.Jobs) != 1 {
				t.Fatal(page, err)
			}
			if err := st.CancelJob(ctx, page.Jobs[0].JobID); err != nil {
				t.Fatal(err)
			}
		}
		deadPDFJob(t, st, f, key, code)
	}
	if _, err := st.AddExclusion(ctx, "one", "skip", "test"); err != nil {
		t.Fatal(err)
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
	restart(2)
	jobs, err := st.LeaseJobs(ctx, "refresh_file", 10, time.Minute)
	if err != nil || len(jobs) != 2 {
		t.Fatal(jobs, err)
	}
	for _, j := range jobs {
		f, err := st.GetFileByRowID(ctx, j.FileRowID)
		if err != nil || (f.Filename != "old.jpg" && f.Filename != "new.jpeg") || j.PipelineKey != "media-v1:local" {
			t.Fatal("unexpected preview", f, j, err)
		}
		if err := st.FailJob(ctx, j.JobID, j.LeaseToken, "extract_budget", true, 0); err != nil {
			t.Fatal(err)
		}
	}
	restart(0)
}

func TestJPEGUpgradePreservesSummariesAndRechecksVision(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	p, err := st.AddModelProfile(ctx, 0, ModelProfile{
		ProfileID: "vision", Role: "summarizer", Adapter: "openai_chat", Approved: true,
		Endpoint: "https://example.invalid", ModelID: "test", Options: map[string]any{"modalities": []string{"image"}},
	}, "primary", "test")
	if err != nil {
		t.Fatal(err)
	}
	emb, err := st.AddModelProfile(ctx, 0, ModelProfile{
		ProfileID: "embed", Role: "embeddings", Adapter: "openai_embeddings", Approved: true,
		Endpoint: "https://example.invalid", ModelID: "embed",
	}, "primary", "test")
	if err != nil {
		t.Fatal(err)
	}
	gen, err := st.EnsureEmbeddingGeneration(ctx, emb.ProfileRowID, "fixture", 1, "fn", "sum", "q")
	if err != nil {
		t.Fatal(err)
	}
	old := mediaFile(t, st, "old.jpg")
	pdfPreview(t, st, old, "image_preview", 0)
	if err := st.SaveSummary(ctx, SummaryRecord{FileRowID: old.FileRowID, FileRevision: 1,
		ProfileRowID: p.ProfileRowID, ContentSummary: "Prior model description"}); err != nil {
		t.Fatal(err)
	}
	vec, err := NormalizeAndEncode([]float32{1})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSummaryVector(ctx, old.FileRowID, 1, gen.GenerationID, 1, "original", vec); err != nil {
		t.Fatal(err)
	}

	missed := mediaFile(t, st, "IMG_1234.jpg")
	sample := SampleRecord{Method: "image_metadata", ExtractorVersion: "media-v1", SampleHash: "hash", DetectedMIME: "image/jpeg"}
	facts := map[string]any{"visual_status": "unavailable", "width": 4000}
	if err := st.SaveSampleAndFacts(ctx, missed.FileRowID, 1, sample, facts, "metadata_only"); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSummary(ctx, SummaryRecord{FileRowID: missed.FileRowID, FileRevision: 1, ContentSummary: "Local metadata"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PrepareForStartup(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateRootHealth(ctx, "one", "ready", nil, nil); err != nil {
		t.Fatal(err)
	}
	queue := func(want int) {
		t.Helper()
		if n, err := st.QueueMissingPreviews(ctx, "one", nil); err != nil || n != want {
			t.Fatalf("queued %d, want %d: %v", n, want, err)
		}
	}
	queue(0)
	if err := st.SetRootModelGrant(ctx, "one", p.ProfileRowID, "selected_content", "test"); err != nil {
		t.Fatal(err)
	}
	queue(1)
	jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute)
	if err != nil || len(jobs) != 1 || jobs[0].FileRowID != missed.FileRowID || !strings.HasSuffix(jobs[0].PipelineKey, ":vision") {
		t.Fatal(jobs, err)
	}
	j := jobs[0]
	if err := st.SaveJobPreview(ctx, j, missed.FileID, sample, facts, "metadata_only", nil); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteJob(ctx, j.JobID, j.LeaseToken); err != nil {
		t.Fatal(err)
	}
	queue(0)
	// Even an explicit metadata refresh cannot replace a model summary.
	if err := st.SaveSummary(ctx, SummaryRecord{FileRowID: old.FileRowID, FileRevision: 1, ContentSummary: "Local metadata"}); err != nil {
		t.Fatal(err)
	}
	detail, err := st.GetFileDetail(ctx, old.FileID, &gen.GenerationID)
	if err != nil || detail.Summary == nil || detail.Summary.ContentSummary != "Prior model description" ||
		detail.Summary.ProfileRowID != p.ProfileRowID || !detail.HasSumVec {
		t.Fatal(detail, err)
	}
}
