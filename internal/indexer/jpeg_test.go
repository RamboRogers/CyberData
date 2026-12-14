// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestJPEGPreviewReadAllowance(t *testing.T) {
	// Use small limits so the regression test exercises both budgets without
	// making every platform encode a multi-megabyte photo.
	const general = 8192
	img := image.NewGray(image.Rect(0, 0, 1600, 1200))
	var photo, other bytes.Buffer
	if err := jpeg.Encode(&photo, img, nil); err != nil {
		t.Fatal(err)
	}
	if photo.Len() <= general {
		t.Fatal("JPEG must exceed the general allowance")
	}
	enc := png.Encoder{CompressionLevel: png.NoCompression}
	if err := enc.Encode(&other, img); err != nil {
		t.Fatal(err)
	}
	// Place 300 KB of opaque metadata before the dimensions.
	block := append([]byte{0xff, 0xef, 0xea, 0x62}, bytes.Repeat([]byte("private-marker!"), 4000)...)
	largeHeader := bytes.Join([][]byte{photo.Bytes()[:2], bytes.Repeat(block, 5), photo.Bytes()[2:]}, nil)
	for _, tc := range []struct {
		name   string
		src    []byte
		limit  int64
		status string
	}{
		{"large header", largeHeader, 128 << 10, "sampled"},
		{"shared budget", photo.Bytes(), int64(photo.Len()), "jpeg_limit"},
		{"no remaining bytes", photo.Bytes(), 256, "jpeg_limit"},
		{"PNG with JPG extension", other.Bytes(), 4 << 20, "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, dir := testEngine(t)
			ctx := t.Context()
			e.Config.Sampling.MaxSourceBytes = general
			e.Config.Sampling.MaxJPEGSourceBytes = tc.limit
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var req struct {
					Messages []struct{ Content json.RawMessage }
				}
				var parts []struct {
					ImageURL struct{ URL string } `json:"image_url"`
				}
				if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) != 2 ||
					json.Unmarshal(req.Messages[1].Content, &parts) != nil || len(parts) != 2 {
					t.Error("missing image")
					w.WriteHeader(500)
					return
				}
				data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(parts[1].ImageURL.URL, "data:image/jpeg;base64,"))
				cfg, decodeErr := jpeg.DecodeConfig(bytes.NewReader(data))
				if err != nil || decodeErr != nil || cfg.Width != 1024 || cfg.Height != 768 || bytes.Contains(data, []byte("private-marker")) {
					t.Error("expected a resized JPEG without source metadata")
				}
				fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"summary\":\"test photo\"}"}}]}`)
			}))
			defer server.Close()
			addSummarizer(t, e, "vision", server.URL, "primary", true, true)
			if err := os.WriteFile(filepath.Join(dir, "IMG_001.jpg"), tc.src, 0600); err != nil {
				t.Fatal(err)
			}
			if err := e.ScanRoot(ctx, "r", "manual"); err != nil {
				t.Fatal(err)
			}
			job := nextPreview(t, e)
			e.processRefreshFile(ctx, job)
			file, err := e.Store.GetFileByRowID(ctx, job.FileRowID)
			if err != nil || file.Facts["visual_status"] != tc.status {
				t.Fatalf("expected %s, got %+v, %v", tc.status, file, err)
			}
			sample, err := e.Store.GetSampleByRowID(ctx, job.FileRowID, job.FileRevision)
			if err != nil {
				t.Fatal(err)
			}
			if tc.status == "sampled" {
				if calls.Load() != 1 || sample.Method != "image_preview" || sample.SourceBytesRead <= general || sample.SourceBytesRead > tc.limit {
					t.Fatalf("unexpected calls or byte accounting: %d, %+v", calls.Load(), sample)
				}
			} else if calls.Load() != 0 || sample.Method != "image_metadata" {
				t.Fatalf("expected metadata only, got %d calls, %+v", calls.Load(), sample)
			}
		})
	}
}
