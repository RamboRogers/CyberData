// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"slices"
	"testing"
)

func TestMP4MediaTagsAndTracks(t *testing.T) {
	// ISO metadata can contain large cover images or sensitive free text.
	tag := func(kind, value string) []byte {
		return mediaBox(kind, mediaBox("data", []byte{0, 0, 0, 1, 0, 0, 0, 0}, []byte(value)))
	}
	ilst := mediaBox("ilst", tag("\xa9nam", "Travel Diary"), tag("\xa9ART", "Example Artist"),
		tag("\xa9day", "2024"), tag("\xa9cmt", "private"), tag("\xa9gen", "bad\ncontrol"),
		mediaBox("covr", make([]byte, 1<<20)))
	meta := mediaBox("udta", mediaBox("meta", make([]byte, 4), ilst))
	be := binary.BigEndian
	lang := make([]byte, 24)
	be.PutUint16(lang[20:], 5<<10|14<<5|7) // ISO 639-2 "eng"
	audio := make([]byte, 28)
	be.PutUint16(audio[16:], 2)
	be.PutUint16(audio[24:], 48000)
	track := func(handler, codec string, desc []byte) []byte {
		stsd := mediaBox("stsd", []byte{0, 0, 0, 0, 0, 0, 0, 1}, mediaBox(codec, desc))
		return mediaBox("trak", mediaBox("mdia", mediaBox("mdhd", lang), mediaBox("hdlr", make([]byte, 8), []byte(handler)), mediaBox("minf", mediaBox("stbl", stsd))))
	}
	brand := mediaBox("ftyp", []byte("isom0000"))
	payload := mediaBox("mdat", make([]byte, 1<<20))
	moov := mediaBox("moov", track("vide", "avc1", nil), track("soun", "mp4a", audio), meta)
	data := bytes.Join([][]byte{brand, payload, moov}, nil)
	out, err := probeOther(data, "", 2048)
	if err != nil {
		t.Fatal(err)
	}
	if out.movie != (movieLayout{mdat: int64(len(brand)), mdatEnd: int64(len(brand) + len(payload)),
		moov: int64(len(brand) + len(payload)), moovEnd: int64(len(data))}) {
		t.Fatalf("incorrect box offsets: %+v", out.movie)
	}
	if out.Method != "mp4_metadata" || out.Facts["title"] != "Travel Diary" || out.Facts["artist"] != "Example Artist" ||
		out.Facts["date"] != "2024" || out.Facts["genre"] != nil || out.Facts["video_codec"] != "avc1" ||
		out.Facts["audio_codec"] != "mp4a" || out.Facts["audio_tracks"] != 1 || out.Facts["audio_channels"] != uint32(2) ||
		out.Facts["sample_rate_hz"] != uint32(48000) || !slices.Equal(out.Facts["languages"].([]string), []string{"eng"}) {
		t.Fatalf("unexpected facts: %+v", out)
	}
	raw, _ := json.Marshal(out)
	if bytes.Contains(raw, []byte("private")) {
		t.Fatal("private comment surfaced")
	}

	// QuickTime keyed metadata stores a one-based index in the item name.
	keys := mediaBox("keys", []byte{0, 0, 0, 0, 0, 0, 0, 2}, mediaBox("mdta", []byte("com.apple.quicktime.title")),
		mediaBox("mdta", []byte("com.apple.quicktime.location.ISO6709")))
	items := mediaBox("ilst", tag("\x00\x00\x00\x01", "Coast"), tag("\x00\x00\x00\x02", "private"))
	oldTags := mediaBox("udta", mediaBox("\xa9ART", []byte{0, 5, 0, 0}, []byte("Marie")))
	quickTime := mediaBox("moov", track("vide", "hvc1", nil), mediaBox("meta", keys, items), oldTags)
	legacy, err := probeOther(quickTime, "mov", 2048)
	if err != nil || legacy.MimeType != "video/quicktime" || legacy.Facts["artist"] != "Marie" {
		t.Fatalf("legacy QuickTime: %+v, %v", legacy, err)
	}
	file := append(mediaBox("ftyp", []byte("qt  0000")), quickTime...)
	mov, err := probeOther(file, "", 2048)
	if err != nil || mov.MimeType != "video/quicktime" || mov.Facts["title"] != "Coast" || mov.Facts["artist"] != "Marie" {
		t.Fatalf("QuickTime metadata: %+v, %v", mov, err)
	}
	raw, _ = json.Marshal(mov)
	if bytes.Contains(raw, []byte("private")) {
		t.Fatal("location surfaced")
	}
}

func ebmlBox(id uint32, fields ...[]byte) []byte {
	// Use both one-byte and four-byte VINT sizes in the same fixture.
	data := bytes.Join(fields, nil)
	h := bytes.TrimLeft(binary.BigEndian.AppendUint32(nil, id), "\x00")
	if len(data) < 127 {
		h = append(h, 0x80|byte(len(data)))
	} else {
		h = binary.BigEndian.AppendUint32(h, 1<<28|uint32(len(data)))
	}
	return append(h, data...)
}

func TestMatroskaMediaTagsAndTracks(t *testing.T) {
	b := ebmlBox
	info := b(mkvInfo, b(0x7ba9, []byte("Travel Diary")),
		b(0x4489, binary.BigEndian.AppendUint64(nil, math.Float64bits(1750))),
		b(0x2ad7b1, []byte{0x1e, 0x84, 0x80}))
	video := b(0xae, b(0x83, []byte{1}), b(0x86, []byte("V_VP9")),
		b(0xe0, b(0xb0, []byte{0x07, 0x80}), b(0xba, []byte{0x04, 0x38})))
	audio := b(0xae, b(0x83, []byte{2}), b(0x86, []byte("A_OPUS")), b(0x22b59c, []byte("eng")),
		b(0xe1, b(0x9f, []byte{2}), b(0xb5, binary.BigEndian.AppendUint32(nil, math.Float32bits(48000)))))
	tag := func(k, v string) []byte {
		return b(0x67c8, b(0x45a3, []byte(k)), b(0x4487, []byte(v)))
	}
	tags := b(mkvTags, b(0x7373, b(0x63c0), tag("ARTIST", "Example Artist"), tag("DATE_RELEASED", "2024"), tag("COMMENT", "private")),
		b(0x7373, b(0x63c0, b(0x63c5, []byte{1})), tag("TITLE", "private track name")))
	segment := b(mkvSegment, info, b(mkvTracks, video, audio), b(mkvCluster, make([]byte, 1<<20)), tags)
	for _, doc := range []string{"matroska", "webm"} {
		data := append(b(ebmlHeader, b(0x4282, []byte(doc))), segment...)
		out, err := probeOther(data, "", 2048)
		if err != nil {
			t.Fatal(err)
		}
		if out.Method != "matroska_metadata" || out.Facts["title"] != "Travel Diary" || out.Facts["artist"] != "Example Artist" ||
			out.Facts["date"] != "2024" || out.Facts["video_codec"] != "V_VP9" || out.Facts["audio_codec"] != "A_OPUS" ||
			out.Facts["audio_channels"] != uint32(2) || out.Facts["sample_rate_hz"] != uint32(48000) ||
			out.Facts["width"] != uint32(1920) || out.Facts["height"] != uint32(1080) || out.Facts["duration_ms"] != uint64(3500) ||
			!slices.Equal(out.Facts["languages"].([]string), []string{"eng"}) {
			t.Fatalf("%s: %+v", doc, out)
		}
		if (doc == "webm") != (out.MimeType == "video/webm") {
			t.Fatalf("unexpected MIME %q", out.MimeType)
		}
		raw, _ := json.Marshal(out)
		if bytes.Contains(raw, []byte("private")) {
			t.Fatal("private tag surfaced")
		}
		if _, err := probeOther(data, "", 512); err != ErrBudgetExceeded {
			t.Fatalf("budget: %v", err)
		}
	}
}

func TestMatroskaBoundaries(t *testing.T) {
	b := ebmlBox
	header := b(ebmlHeader, b(0x4282, []byte("matroska")))
	audio := b(0xae, b(0x83, []byte{2}), b(0x86, []byte("A_OPUS")))
	// Unknown segment and cluster lengths are valid for streaming files.
	live := bytes.Join([][]byte{header, {0x18, 0x53, 0x80, 0x67, 0xff}, b(mkvTracks, audio), {0x1f, 0x43, 0xb6, 0x75, 0xff, 0, 0}}, nil)
	out, err := probeOther(live, "", 0)
	if err != nil || out.MimeType != "audio/x-matroska" || out.Facts["audio_codec"] != "A_OPUS" {
		t.Fatalf("%+v %v", out, err)
	}
	for _, enc := range [][]byte{b(0x5035), b(0x5033, []byte{1})} {
		protected := b(0xae, b(0x6d80, b(0x6240, enc)))
		if _, err := probeOther(append(header, b(mkvSegment, b(mkvTracks, audio, protected))...), "mkv", 0); err != ErrEncryptedFile {
			t.Fatalf("encrypted: %v", err)
		}
	}
	for _, bad := range [][]byte{
		{0x1a, 0x45, 0xdf, 0xa3, 0}, {0x1a, 0x45, 0xdf, 0xa3, 0x40}, append(header, b(mkvSegment, []byte{0x00, 0x80})...),
		append(header, b(mkvSegment, []byte{0xae, 0xff})...), append(header, b(mkvSegment, []byte{0xae, 0x87, 0x00})...),
	} {
		if _, err := probeOther(bad, "mkv", 0); err != ErrUnsupportedFile {
			t.Fatalf("malformed: %v", err)
		}
	}
	if _, err := probeOther(append(header, b(mkvSegment, bytes.Repeat([]byte{0xec, 0x80}, 4097))...), "mkv", 0); err != ErrBudgetExceeded {
		t.Fatalf("element budget: %v", err)
	}
}

func TestMatroskaIndexedTailTags(t *testing.T) {
	b := ebmlBox
	seekHead := func(offset uint32) []byte {
		return b(mkvSeekHead, b(0x4dbb, b(0x53ab, binary.BigEndian.AppendUint32(nil, mkvTags)), b(0x53ac, binary.BigEndian.AppendUint32(nil, offset))))
	}
	tracks := b(mkvTracks, b(0xae, b(0x83, []byte{1}), b(0x86, []byte("V_VP9"))))
	clusters := bytes.Repeat(b(mkvCluster, make([]byte, 256)), 2000)
	tags := b(mkvTags, b(0x7373, b(0x67c8, b(0x45a3, []byte("TITLE")), b(0x4487, []byte("Sunset")))))
	offset := uint32(len(seekHead(0)) + len(tracks) + len(clusters))
	data := append(b(ebmlHeader, b(0x4282, []byte("matroska"))), b(mkvSegment, seekHead(offset), tracks, clusters, tags)...)
	out, err := probeOther(data, "mkv", 1024)
	if err != nil || out.Facts["title"] != "Sunset" {
		t.Fatalf("indexed tags: %+v, %v", out, err)
	}
}
