// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image/jpeg"
	"io"
	"slices"
	"testing"
)

func TestDecoderInputWithTrailingMovieHeader(t *testing.T) {
	for _, extended := range []bool{false, true} {
		prefix := mediaBox("ftyp", []byte("isom0000"))
		data := mediaBox("mdat", bytes.Repeat([]byte("X"), 1<<20))
		if extended {
			binary.BigEndian.PutUint32(data, 1)
			binary.BigEndian.PutUint64(data[8:], uint64(len(data)))
		}
		trailer := mediaBox("moov", mediaBox("mvhd", make([]byte, 20)))
		all := bytes.Join([][]byte{prefix, data, trailer}, nil)
		mr := NewMeteredReaderAt(bytes.NewReader(all), int64(len(all)), 1024)
		layout := movieLayout{int64(len(prefix)), int64(len(prefix) + len(data)), int64(len(prefix) + len(data)), int64(len(all))}
		input := decoderInput(mr, layout)
		if input == nil {
			t.Fatal("missing video input")
		}
		got, err := io.ReadAll(input)
		if err != nil || len(got) != 1024 || mr.BytesRead() != 1024 || !bytes.HasSuffix(got, trailer) || !bytes.Equal(got[:len(prefix)], prefix) {
			t.Fatalf("invalid decoder input, read %d bytes: %v", mr.BytesRead(), err)
		}
		box := got[len(prefix):]
		n := uint64(binary.BigEndian.Uint32(box))
		if extended {
			n = binary.BigEndian.Uint64(box[8:])
		}
		if n != uint64(len(box)-len(trailer)) {
			t.Fatal("incorrect shortened mdat size")
		}
		if decoderInput(mr, layout) != nil {
			t.Error("permitted a second read over budget")
		}
	}
}

func TestContactSheetDropsBlankAndRepeatedFrames(t *testing.T) {
	var log, pixels bytes.Buffer
	for i, value := range []byte{0, 40, 41, 80, 110, 180, 210, 255} {
		fmt.Fprintf(&log, "[Parsed_showinfo_5 @ 0x0] n:  %d pts:    %d pts_time:%d.125\n", i, i, i)
		pixels.Write(bytes.Repeat([]byte{value}, frameBytes))
	}
	r := headerFacts("mp4_metadata", "video/mp4", map[string]any{})
	attachFrames(r, pixels.Bytes(), log.Bytes(), false)
	times, _ := r.Facts["frame_times_ms"].([]int64)
	if r.Method != "video_frames" || !slices.Equal(times, []int64{1125, 4125, 6125}) || len(r.Ranges) != 4 {
		t.Fatalf("frame selection %v, ranges %+v", times, r.Ranges)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(r.ImageJPEG))
	if err != nil || cfg.Width != frameWidth || cfg.Height != 3*frameHeight {
		t.Fatal(cfg, err)
	}
	for _, bad := range [][]byte{nil, []byte("untrusted input"), log.Bytes()} {
		fallback := headerFacts("matroska_metadata", "video/webm", map[string]any{})
		attachFrames(fallback, make([]byte, frameBytes), bad, false)
		if fallback.Method != "matroska_metadata" || len(fallback.ImageJPEG) != 0 {
			t.Fatal("published an unusable preview")
		}
	}
}

func TestDecoderOutputBound(t *testing.T) {
	out := &limitedOutput{limit: 32}
	if _, err := io.Copy(out, io.LimitReader(bytes.NewReader(make([]byte, 64)), 64)); err == nil || out.buf.Len() > 32 {
		t.Fatal("oversized output accepted")
	}
}
