// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/extract"
	"github.com/RamboRogers/cyberdata/v2/internal/policy"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestDescriptiveMediaName(t *testing.T) {
	for _, name := range []string{
		"", "IMG_2034", "VID_0001", "GOPR0036", "DSCF4877", "DJI_0001", "PXL_20221231_200101020",
		"20241214-130523", "Untitled (2)", "Video 1080p x264", "ac190fb7-85c5-46d3-aaaa-e78909cb32aa",
	} {
		if descriptiveMediaName(name) {
			t.Errorf("mistook %q for a description", name)
		}
	}
	for _, name := range []string{"Annual Picnic", "Boat trip 4k", "Wedding", "2025-07-04 花火", "IMG_2034 Beach"} {
		if !descriptiveMediaName(name) {
			t.Errorf("missed description in %q", name)
		}
	}
}

func TestMediaPreviewDecisions(t *testing.T) {
	e, _ := testEngine(t)
	for _, test := range []struct {
		filename, title, mime, expected string
		manual                          bool
	}{
		{"VID_0001.mkv", "Garden tour", "video/x-matroska", "identified", false},
		{"Garden tour.mp4", "", "video/mp4", "identified", false},
		{"Garden tour.mp4", "", "video/mp4", "no_decoder", true},
		{"VID_0001.mp4", "Untitled", "video/mp4", "no_decoder", false},
		{"IMG_1234.jpg", "", "image/jpeg", "no_vision", false},
		{"IMG_1234.avif", "", "image/avif", "no_decoder", false},
		{"001.m4a", "", "audio/mp4", "", false},
	} {
		t.Run(test.filename+"/"+test.expected, func(t *testing.T) {
			job := store.IndexJob{PipelineKey: "media-v1:local"}
			if test.manual {
				job.PipelineKey = "label_selected:p1:manual"
			}
			f := &store.FileRecord{Filename: test.filename, RootID: "r"}
			sample := &extract.Result{MimeType: test.mime, Facts: map[string]any{"title": test.title, "camera_model": "Alpha"}}
			out, changed := e.mediaPreview(t.Context(), f, job, sampleRequest{}, sample)
			status, _ := out.Facts["visual_status"].(string)
			if changed || out != sample || status != test.expected || len(out.ImageJPEG) != 0 {
				t.Fatalf("unexpected media selection %q: %+v", status, out)
			}
		})
	}
}

func TestBuildMediaMetadataSummaryAndSkipVLM(t *testing.T) {
	e, dir := testEngine(t)

	// Photo with descriptive artist/description skips VLM even with generic filename
	photoJob := store.IndexJob{PipelineKey: "media-v1:local"}
	photoFile := &store.FileRecord{Filename: "IMG_9999.dng", RootID: "r", FileFamily: "image"}
	photoSample := &extract.Result{
		Method:     "raw_metadata",
		MimeType:   "image/x-adobe-dng",
		SampleHash: "hash1",
		Facts: map[string]any{
			"format":       "DNG",
			"camera_make":  "Canon",
			"camera_model": "EOS R5",
			"lens_model":   "RF 24-70mm",
			"captured_at":  "2025-07-04T18:30:00",
			"description":  "Fireworks over harbor",
			"width":        8192,
			"height":       5464,
		},
	}
	out, changed := e.mediaPreview(t.Context(), photoFile, photoJob, sampleRequest{}, photoSample)
	if changed || out.Facts["visual_status"] != "identified" {
		t.Fatalf("expected descriptive RAW photo to skip VLM, got %+v", out.Facts)
	}
	sum := buildMediaMetadataSummary(photoFile, out)
	if sum == nil || sum.ProfileRowID != 0 || sum.SummaryPromptVersion != "media-metadata-v1" ||
		!strings.Contains(sum.ContentSummary, "Canon EOS R5") || !strings.Contains(sum.ContentSummary, "Fireworks over harbor") {
		t.Fatalf("unexpected RAW metadata summary: %+v", sum)
	}

	// End-to-end FLAC indexing without any summarizer/VLM configured
	var si [34]byte
	binary.BigEndian.PutUint64(si[10:18], (uint64(96000)<<44)|(uint64(1)<<41)|(uint64(23)<<36)|uint64(96000*60))
	le := binary.LittleEndian
	var vc bytes.Buffer
	vc.Write(le.AppendUint32(nil, 4))
	vc.WriteString("test")
	tags := []string{"TITLE=Blue in Green", "ARTIST=Miles Davis", "ALBUM=Kind of Blue", "GENRE=Jazz", "DATE=1959"}
	vc.Write(le.AppendUint32(nil, uint32(len(tags))))
	for _, kv := range tags {
		vc.Write(le.AppendUint32(nil, uint32(len(kv))))
		vc.WriteString(kv)
	}
	flacData := bytes.Join([][]byte{
		[]byte("fLaC"),
		append([]byte{0x00, 0, 0, 34}, si[:]...),
		append([]byte{0x84, byte(vc.Len() >> 16), byte(vc.Len() >> 8), byte(vc.Len())}, vc.Bytes()...),
	}, nil)

	path := filepath.Join(dir, "03.flac")
	if err := os.WriteFile(path, flacData, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := policy.FileIdentity(path, info)
	if err != nil {
		t.Fatal(err)
	}
	up, err := e.Store.UpsertFileInventory(t.Context(), store.FileRecord{
		RootID: "r", RelativePath: "03.flac", AbsolutePath: path, Filename: "03.flac",
		Extension: "flac", FileFamily: "audio", SizeBytes: info.Size(),
		ModifiedAt: info.ModTime().UnixMilli(), StatSignature: fileSignature(id, info), FSIdentity: id,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Store.UpdateRootHealth(t.Context(), "r", "ready", nil, nil); err != nil {
		t.Fatal(err)
	}
	if n, err := e.Store.QueuePreviews(t.Context(), "r", nil, []int64{up.FileRowID}, false); err != nil || n != 1 {
		t.Fatalf("expected 1 queued FLAC job, got %d (%v)", n, err)
	}
	runWorkers(t, e)
	waitForQueue(t, e, func(q store.QueueStats) bool { return q.Queued == 0 && q.Leased == 0 })

	det, err := e.Store.GetFileDetail(t.Context(), up.FileID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if det.File.IndexState != "ready" || det.Sample == nil || det.Sample.Method != "audio_metadata" {
		t.Fatalf("unexpected FLAC file state: %+v %+v", det.File, det.Sample)
	}
	if det.Summary == nil || det.Summary.SummaryModel != "local-metadata" ||
		!strings.Contains(det.Summary.ContentSummary, "Miles Davis") ||
		!strings.Contains(det.Summary.ContentSummary, "Kind of Blue") ||
		!strings.Contains(det.Summary.ContentSummary, "24-bit") {
		t.Fatalf("expected local metadata summary for FLAC, got %+v", det.Summary)
	}
	for _, query := range []string{"Miles Davis", "Kind of Blue", "lossless", "Jazz"} {
		hits, err := e.Store.SearchLexical(t.Context(), query, store.SearchFilter{RootID: "r", FileFamily: "audio"}, 10)
		if err != nil || len(hits) != 1 || hits[0].FileID != up.FileID {
			t.Fatalf("lexical search %q failed: hits=%+v err=%v", query, hits, err)
		}
	}
}
