// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestPagePermissionIsPinnedToFolderProfileAndRevision(t *testing.T) {
	s, dir := newServiceFixture(t)
	ctx := t.Context()
	f, err := s.Store.UpsertFileInventory(ctx, store.FileRecord{SizeBytes: 100, RootID: "r", Filename: "scan.pdf", RelativePath: "scan.pdf", AbsolutePath: filepath.Join(dir, "scan.pdf"), FileFamily: "pdf", StatSignature: "1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Store.UpsertModelProfile(ctx, store.ModelProfile{ProfileID: "vision", Role: "summarizer", Adapter: "openai_chat", Endpoint: "http://localhost:8000", ModelID: "fixture", Approved: true, Options: map[string]any{"modalities": []string{"text", "image"}}}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetActiveModelProfile(ctx, 0, p.Role, p.ProfileRowID, "test"); err != nil {
		t.Fatal(err)
	}
	req := PDFPageRequest{FileRevision: 1, Page: 1}
	if _, model, err := s.pdfAccess(ctx, f.FileID, req); err != nil || model != nil {
		t.Fatal("local preview should not select a model")
	}
	req.ProfileID = p.ProfileRowID
	if _, _, err := s.pdfAccess(ctx, f.FileID, req); err == nil {
		t.Fatal("unapproved content request")
	}
	if err := s.SetFolderContentPermission(ctx, "r", p.ProfileRowID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if _, model, err := s.pdfAccess(ctx, f.FileID, req); err != nil || model == nil {
		t.Fatal("approved vision request", err)
	}
	req.FileRevision = 2
	if _, _, err := s.pdfAccess(ctx, f.FileID, req); !errors.Is(err, store.ErrRevisionConflict) {
		t.Fatal("stale file revision")
	}
	req.FileRevision = 1
	req.ProfileID++
	if _, _, err := s.pdfAccess(ctx, f.FileID, req); err == nil {
		t.Fatal("stale profile")
	}
	req.ProfileID--
	// A text-only primary can use a separately permitted vision fallback.
	text, err := s.Store.UpsertModelProfile(ctx, store.ModelProfile{Role: "summarizer", ProfileID: "text", Adapter: "openai_chat", Endpoint: "http://localhost:8000", ModelID: "text", Approved: true}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetModelChain(ctx, 0, "summarizer", []int64{text.ProfileRowID, p.ProfileRowID}, "test"); err != nil {
		t.Fatal(err)
	}
	det, err := s.InspectFile(ctx, f.FileID, nil)
	if err != nil || !det.CanSummarize || det.VisionProfileID != p.ProfileRowID {
		t.Fatal("missing eligible vision fallback", det, err)
	}
	if _, model, err := s.pdfAccess(ctx, f.FileID, req); err != nil || model.ProfileRowID != p.ProfileRowID {
		t.Fatal("approved vision fallback", err)
	}
	if err := s.SetFolderNamesOnly(ctx, "r", "", true, "test"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.pdfAccess(ctx, f.FileID, req); err == nil {
		t.Fatal("names-only override ignored")
	}
}
