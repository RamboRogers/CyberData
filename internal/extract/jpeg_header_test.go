// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image/jpeg"
	"testing"
)

func TestJPEGSkipsLargeMetadata(t *testing.T) {
	raw := encodedFixture(t, "jpeg", 1600, 1200)
	data := bytes.Clone(raw[:2])
	segment := func(marker byte, payload []byte) {
		data = binary.BigEndian.AppendUint16(append(data, 0xff, marker), uint16(len(payload)+2))
		data = append(data, payload...)
	}
	// Exercise large color profiles, extended XMP and comments, including
	// marker-like bytes inside the payloads and fill bytes between segments.
	segment(0xe0, []byte("JFIF\x00\x01\x02\x00\x00\x01\x00\x01\x00\x00"))
	for _, marker := range []byte{0xe1, 0xe1, 0xe2, 0xe2, 0xfe, 0xef} {
		data = append(data, 0xff)
		segment(marker, bytes.Repeat([]byte("private\xff\xda\x00"), 6000))
	}
	segment(0xe1, append([]byte("Exif\x00\x00"), testPhotoEXIF(binary.LittleEndian)...))
	data = append(data, raw[2:]...)
	if _, err := jpeg.DecodeConfig(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}

	for _, metadata := range []bool{true, false} {
		// Neither pass has enough budget to read the skipped segments.
		limit := int64(2048)
		if !metadata {
			limit += int64(len(raw))
		}
		r := NewMeteredReaderAt(bytes.NewReader(data), int64(len(data)), limit)
		var sniff [512]byte
		if _, err := r.ReadAt(sniff[:], 0); err != nil {
			t.Fatal(err)
		}
		res, err := sampleImage(r, "jpg", Budget{ImageMetadataOnly: metadata}, sniff[:])
		if err != nil || r.BytesRead() > limit {
			t.Fatalf("metadata=%t: %d bytes read: %v", metadata, r.BytesRead(), err)
		}
		if res.Facts["width"] != 1600 || res.Facts["height"] != 1200 ||
			res.Facts["orientation"] != 6 || res.Facts["camera_make"] != "ABC" {
			t.Fatal(res.Facts)
		}
		if metadata {
			if res.Method != "image_metadata" || len(res.ImageJPEG) != 0 {
				t.Fatal("metadata pass produced pixels")
			}
			continue
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(res.ImageJPEG))
		if err != nil || cfg.Width != 768 || cfg.Height != 1024 || bytes.Contains(res.ImageJPEG, []byte("private")) {
			t.Fatalf("bad rotated preview: %+v %v", cfg, err)
		}
	}
}

func TestJPEGHeaderBounds(t *testing.T) {
	for _, tc := range []struct {
		name     string
		segments []byte
		want     error
	}{
		{"short length", []byte{0xff, 0xe1, 0, 1}, ErrMalformedImage},
		{"past EOF", []byte{0xff, 0xfe, 0xff, 0xff, 0x42}, ErrMalformedImage},
		{"truncated marker", []byte{0xff, 0xe2, 0}, ErrMalformedImage},
		{"missing scan", []byte{0xff, 0xd9}, ErrMalformedImage},
		{"too many segments", bytes.Repeat([]byte{0xff, 0xef, 0, 2}, 1025), ErrBudgetExceeded},
		{"too many fill bytes", bytes.Repeat([]byte{0xff}, 1026), ErrBudgetExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := append([]byte{0xff, 0xd8}, tc.segments...)
			if res, err := testImageSample(data, DefaultMaxSourceBytes); res != nil || !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
		})
	}
}
