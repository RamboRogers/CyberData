// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDatabasePathIsLiteral(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Work #1 %20", "cyberdata.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSchedule(t.Context(), "03:00", "Local", "test"); err != nil {
		t.Fatal(err)
	}
}

func TestDualVectorLifecycleAndCosine(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open memory db: %v", err)
	}
	defer st.Close()

	// Add synthetic temp root
	tmp := t.TempDir()
	root, err := st.AddRoot(ctx, "r1", tmp, "TestRoot", "", "test")
	if err != nil {
		t.Fatalf("add root: %v", err)
	}

	embProf, err := st.UpsertModelProfile(ctx, ModelProfile{
		Role: "embeddings", ProfileID: "emb", Adapter: "nemotron_v2",
		Endpoint: "http://example.invalid/v2/embed", ModelID: "test-emb", Approved: true,
	}, "test")
	if err != nil {
		t.Fatalf("upsert emb: %v", err)
	}
	sumProf, err := st.UpsertModelProfile(ctx, ModelProfile{
		Role: "summarizer", ProfileID: "sum", Adapter: "openai_chat",
		Endpoint: "http://example.invalid/v1/chat/completions", ModelID: "test-sum", Approved: true,
	}, "test")
	if err != nil {
		t.Fatalf("upsert sum: %v", err)
	}

	if _, err := st.ActivateModelProfile(ctx, 0, "embeddings", embProf.ProfileRowID, "test"); err != nil {
		t.Fatal(err)
	}
	gen, err := st.EnsureEmbeddingGeneration(ctx, embProf.ProfileRowID, "fp1", 4, "fn1", "sum1", "q1")
	if err != nil {
		t.Fatalf("ensure gen: %v", err)
	}
	if gen.State != "serving" {
		t.Fatalf("expected first generation serving, got %s", gen.State)
	}

	// File 1: descriptive filename, NO summary
	f1, err := st.UpsertFileInventory(ctx, FileRecord{
		RootID: root.RootID, RelativePath: "Garden/Greenhouse Irrigation Timetable.pdf",
		AbsolutePath: tmp + "/Garden/Greenhouse Irrigation Timetable.pdf",
		Filename:     "Greenhouse Irrigation Timetable.pdf", Extension: "pdf", FileFamily: "pdf",
		SizeBytes: 100, StatSignature: "sig1", ModifiedAt: NowMs(),
	}, nil)
	if err != nil {
		t.Fatalf("upsert f1: %v", err)
	}

	// File 2: opaque filename, rich summary
	f2, err := st.UpsertFileInventory(ctx, FileRecord{
		RootID: root.RootID, RelativePath: "Scans/SCAN_0042.pdf",
		AbsolutePath: tmp + "/Scans/SCAN_0042.pdf",
		Filename:     "SCAN_0042.pdf", Extension: "pdf", FileFamily: "pdf",
		SizeBytes: 200, StatSignature: "sig2", ModifiedAt: NowMs(),
	}, nil)
	if err != nil {
		t.Fatalf("upsert f2: %v", err)
	}

	b1, _ := NormalizeAndEncode([]float32{1, 0, 0, 0})
	b2Name, _ := NormalizeAndEncode([]float32{0, 1, 0, 0})
	b2Sum, _ := NormalizeAndEncode([]float32{0, 0, 1, 0})

	if err := st.SaveFilenameVector(ctx, f1.FileRowID, f1.FileRevision, gen.GenerationID, 4, "h1", b1); err != nil {
		t.Fatalf("save f1 fn vec: %v", err)
	}
	if err := st.SaveFilenameVector(ctx, f2.FileRowID, f2.FileRevision, gen.GenerationID, 4, "h2", b2Name); err != nil {
		t.Fatalf("save f2 fn vec: %v", err)
	}

	// Add sample & summary for f2
	if err := st.SaveSampleAndFacts(ctx, f2.FileRowID, f2.FileRevision, SampleRecord{
		Method: "pdf_text", Ranges: []SampleRange{{Kind: "pages", Start: 1, End: 1, Total: 2}},
		SampleTruncated: true, SourceBytesRead: 50, ExtractorVersion: "v1", SampleHash: "sh2", SampleText: "Roof warranty transfers to buyer.",
	}, map[string]any{"page_count": 2}, "ready"); err != nil {
		t.Fatalf("save sample: %v", err)
	}
	if err := st.SaveSummary(ctx, SummaryRecord{
		FileRowID: f2.FileRowID, FileRevision: f2.FileRevision, ProfileRowID: sumProf.ProfileRowID,
		SummaryPromptVersion: "v1", SummaryInputHash: "ih2", ContentSummary: "Roof leak warranty transfers to the home buyer.",
	}); err != nil {
		t.Fatalf("save summary: %v", err)
	}
	if err := st.SaveSummaryVector(ctx, f2.FileRowID, f2.FileRevision, gen.GenerationID, 4, "hs2", b2Sum); err != nil {
		t.Fatalf("save f2 sum vec: %v", err)
	}

	_ = st.SetRootModelGrant(ctx, root.RootID, embProf.ProfileRowID, "selected_content", "test")
	cands, err := st.LoadVectorCandidates(ctx, gen.GenerationID, embProf.ProfileRowID, SearchFilter{})
	if err != nil {
		t.Fatalf("load candidates: %v", err)
	}
	if len(cands) != 2 {
		t.Fatalf("expected 2 candidates, got %d", len(cands))
	}

	// Query matching f1 filename vector
	hits, err := (ExactCosineSearcher{}).Score([]float32{0.98, 0.05, 0.05, 0}, cands)
	if err != nil || len(hits) != 2 {
		t.Fatalf("score err=%v len=%d", err, len(hits))
	}
	if hits[0].FileID != f1.FileID || hits[0].Reasons[0] != "semantic_filename" {
		t.Fatalf("expected f1 via semantic_filename, got %+v", hits[0])
	}

	// Query matching f2 summary vector
	hits2, err := (ExactCosineSearcher{}).Score([]float32{0.05, 0.05, 0.99, 0}, cands)
	if err != nil {
		t.Fatalf("score2 err=%v", err)
	}
	if hits2[0].FileID != f2.FileID || hits2[0].Reasons[0] != "semantic_summary" {
		t.Fatalf("expected f2 via semantic_summary, got %+v", hits2[0])
	}

	// Revoke content grant -> summary vector must be suppressed immediately while filename vector remains!
	_ = st.SetRootModelGrant(ctx, root.RootID, embProf.ProfileRowID, "names_metadata", "test")
	candsNamesOnly, _ := st.LoadVectorCandidates(ctx, gen.GenerationID, embProf.ProfileRowID, SearchFilter{})
	for _, c := range candsNamesOnly {
		if len(c.SummaryBlob) != 0 {
			t.Fatalf("expected summary vector suppressed under names_metadata grant")
		}
	}
}

func TestRootExclusionFailureRollsBackRoot(t *testing.T) {
	st := activityStore(t)
	ctx := t.Context()
	// Simulate a write failure after the first exclusion has been inserted.
	if _, err := st.AddRoot(ctx, "new", t.TempDir(), "New root", "", "test", "hidden", "hidden"); err == nil {
		t.Fatal("expected duplicate exclusion constraint")
	}
	if _, err := st.GetRoot(ctx, "new"); err != ErrNotFound {
		t.Fatalf("root added without its complete policy: %v", err)
	}
}
