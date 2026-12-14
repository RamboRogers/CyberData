// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func sampleFixtureBytes(t *testing.T, filename string, data []byte, b Budget) (*Result, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), filename)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	return SampleFile(f, int64(len(data)), filename, b)
}

func makeVorbisComment(tags ...string) []byte {
	le := binary.LittleEndian
	var buf bytes.Buffer
	vendor := "cyberdata-test"
	buf.Write(le.AppendUint32(nil, uint32(len(vendor))))
	buf.WriteString(vendor)
	buf.Write(le.AppendUint32(nil, uint32(len(tags))))
	for _, kv := range tags {
		buf.Write(le.AppendUint32(nil, uint32(len(kv))))
		buf.WriteString(kv)
	}
	return buf.Bytes()
}

func makeID3v23(frames ...struct {
	id   string
	body []byte
}) []byte {
	var body bytes.Buffer
	for _, fr := range frames {
		body.WriteString(fr.id)
		body.Write(binary.BigEndian.AppendUint32(nil, uint32(len(fr.body))))
		body.Write([]byte{0, 0})
		body.Write(fr.body)
	}
	sz := body.Len()
	hdr := []byte{
		'I', 'D', '3', 3, 0, 0,
		byte((sz >> 21) & 0x7f), byte((sz >> 14) & 0x7f), byte((sz >> 7) & 0x7f), byte(sz & 0x7f),
	}
	return append(hdr, body.Bytes()...)
}

func TestFLACMetadataAndSkippedPicture(t *testing.T) {
	block := func(last bool, kind byte, payload []byte) []byte {
		b0 := kind
		if last {
			b0 |= 0x80
		}
		n := len(payload)
		h := []byte{b0, byte(n >> 16), byte(n >> 8), byte(n)}
		return append(h, payload...)
	}
	var si [34]byte
	// 96000 Hz, 2 ch, 24-bit, 96000*120 = 11520000 samples (120s)
	packed := (uint64(96000) << 44) | (uint64(1) << 41) | (uint64(23) << 36) | uint64(11520000)
	binary.BigEndian.PutUint64(si[10:18], packed)

	vc := makeVorbisComment(
		"TITLE=So What",
		"ARTIST=Miles Davis",
		"ALBUMARTIST=Miles Davis Quintet",
		"ALBUM=Kind of Blue",
		"GENRE=Jazz",
		"DATE=1959",
		"TRACKNUMBER=1",
		"DISCNUMBER=1/1",
		"COMPOSER=Miles Davis",
		"COMMENT=private-secret",
	)
	pic := make([]byte, 1<<20) // 1 MiB embedded cover art must be skipped, not read!
	data := bytes.Join([][]byte{
		[]byte("fLaC"),
		block(false, 0, si[:]),
		block(false, 6, pic),
		block(true, 4, vc),
		make([]byte, 2048),
	}, nil)

	b := DefaultBudget()
	b.MaxSourceBytes = 8192 // tiny budget proves 1 MiB PICTURE was skipped via seek
	res, err := sampleFixtureBytes(t, "01.flac", data, b)
	if err != nil {
		t.Fatal(err)
	}
	if res.Method != "audio_metadata" || res.MimeType != "audio/flac" ||
		res.Facts["format"] != "FLAC" || res.Facts["title"] != "So What" ||
		res.Facts["artist"] != "Miles Davis" || res.Facts["album_artist"] != "Miles Davis Quintet" ||
		res.Facts["album"] != "Kind of Blue" || res.Facts["genre"] != "Jazz" ||
		res.Facts["date"] != "1959" || res.Facts["track_number"] != "1" ||
		res.Facts["sample_rate_hz"] != uint32(96000) || res.Facts["audio_channels"] != uint32(2) ||
		res.Facts["bit_depth"] != uint32(24) || res.Facts["duration_ms"] != uint64(120000) ||
		res.Facts["has_cover_art"] != true {
		t.Fatalf("unexpected FLAC facts: %+v", res.Facts)
	}
	raw, _ := json.Marshal(res)
	if bytes.Contains(raw, []byte("private-secret")) {
		t.Fatal("private FLAC comment leaked")
	}
}

func TestMP3ID3v2XingAndID3v1(t *testing.T) {
	id3 := makeID3v23(
		struct {
			id   string
			body []byte
		}{"TIT2", append([]byte{0}, "Bohemian Rhapsody"...)},
		struct {
			id   string
			body []byte
		}{"TPE1", append([]byte{0}, "Queen"...)},
		struct {
			id   string
			body []byte
		}{"TPE2", append([]byte{0}, "Queen"...)},
		struct {
			id   string
			body []byte
		}{"TALB", append([]byte{0}, "A Night at the Opera"...)},
		struct {
			id   string
			body []byte
		}{"TCON", append([]byte{0}, "(17)"...)},
		struct {
			id   string
			body []byte
		}{"TYER", append([]byte{0}, "1975"...)},
		struct {
			id   string
			body []byte
		}{"TRCK", append([]byte{0}, "11/12"...)},
		struct {
			id   string
			body []byte
		}{"COMM", append([]byte{0}, "private-comment"...)},
		struct {
			id   string
			body []byte
		}{"APIC", make([]byte, 256<<10)},
	)
	// Valid MPEG1 Layer III 128 kbps 44.1 kHz Stereo frame (417 bytes) with Xing header (1000 frames)
	frame := make([]byte, 417)
	frame[0], frame[1], frame[2], frame[3] = 0xff, 0xfb, 0x90, 0x00
	copy(frame[36:40], "Xing")
	binary.BigEndian.PutUint32(frame[40:44], 1)    // frames flag
	binary.BigEndian.PutUint32(frame[44:48], 1000) // 1000 * 1152 / 44100 = 26122 ms
	frame2 := make([]byte, 417)
	copy(frame2[:4], frame[:4])

	data := bytes.Join([][]byte{id3, frame, frame2}, nil)
	b := DefaultBudget()
	b.MaxSourceBytes = 16384 // proves 256 KiB APIC was skipped!
	res, err := sampleFixtureBytes(t, "track.mp3", data, b)
	if err != nil {
		t.Fatal(err)
	}
	if res.Method != "audio_metadata" || res.MimeType != "audio/mpeg" ||
		res.Facts["title"] != "Bohemian Rhapsody" || res.Facts["artist"] != "Queen" ||
		res.Facts["genre"] != "Rock" || res.Facts["date"] != "1975" ||
		res.Facts["has_cover_art"] != true || res.Facts["sample_rate_hz"] != uint32(44100) ||
		res.Facts["audio_channels"] != uint32(2) || res.Facts["duration_ms"] != uint64(26122) {
		t.Fatalf("unexpected MP3 facts: %+v", res.Facts)
	}
	raw, _ := json.Marshal(res)
	if bytes.Contains(raw, []byte("private-comment")) {
		t.Fatal("private ID3 comment leaked")
	}

	// ID3v1-only MP3 fallback
	id3v1 := make([]byte, 128)
	copy(id3v1[0:3], "TAG")
	copy(id3v1[3:33], "Classic Tune")
	copy(id3v1[33:63], "Old Artist")
	copy(id3v1[63:93], "Old Album")
	copy(id3v1[93:97], "1994")
	id3v1[125], id3v1[126], id3v1[127] = 0, 3, 8 // Track 3, Jazz
	v1Data := bytes.Join([][]byte{frame2, frame2, id3v1}, nil)
	res2, err := sampleFixtureBytes(t, "old.mp3", v1Data, DefaultBudget())
	if err != nil || res2.Facts["title"] != "Classic Tune" || res2.Facts["genre"] != "Jazz" || res2.Facts["track_number"] != "3" {
		t.Fatalf("unexpected ID3v1 MP3: %+v %v", res2, err)
	}
}

func makeOggPage(serial uint32, granule uint64, payload []byte) []byte {
	le := binary.LittleEndian
	var segs []byte
	rem := len(payload)
	for rem >= 255 {
		segs = append(segs, 255)
		rem -= 255
	}
	segs = append(segs, byte(rem))
	hdr := make([]byte, 27)
	copy(hdr[0:4], "OggS")
	le.PutUint64(hdr[6:14], granule)
	le.PutUint32(hdr[14:18], serial)
	hdr[26] = byte(len(segs))
	return bytes.Join([][]byte{hdr, segs, payload}, nil)
}

func TestOggOpusAndVorbisAndTheora(t *testing.T) {
	le := binary.LittleEndian
	// Opus
	opusHead := make([]byte, 19)
	copy(opusHead[:8], "OpusHead")
	opusHead[8], opusHead[9] = 1, 2
	le.PutUint16(opusHead[10:12], 312)
	le.PutUint32(opusHead[12:16], 48000)
	opusTags := append([]byte("OpusTags"), makeVorbisComment("TITLE=Opus Song", "ARTIST=Opus Band", "ALBUM=Opus LP")...)
	opusData := bytes.Join([][]byte{
		makeOggPage(42, 0, opusHead),
		makeOggPage(42, 0, opusTags),
		makeOggPage(42, 48000*10+312, []byte{1, 2, 3}),
	}, nil)
	res, err := sampleFixtureBytes(t, "song.opus", opusData, DefaultBudget())
	if err != nil || res.MimeType != "audio/opus" || res.Facts["title"] != "Opus Song" ||
		res.Facts["duration_ms"] != uint64(10000) || res.Facts["audio_codec"] != "opus" {
		t.Fatalf("unexpected Opus: %+v %v", res, err)
	}

	// Ogg Theora (OGV)
	theora := make([]byte, 42)
	copy(theora[:7], "\x80theora")
	theora[14], theora[15], theora[16] = 0, 0x05, 0x00 // 1280
	theora[17], theora[18], theora[19] = 0, 0x02, 0xd0 // 720
	ogvData := makeOggPage(99, 0, theora)
	resV, err := sampleFixtureBytes(t, "clip.ogv", ogvData, DefaultBudget())
	if err != nil || resV.Method != "ogg_metadata" || resV.MimeType != "video/ogg" ||
		resV.Facts["width"] != uint32(1280) || resV.Facts["height"] != uint32(720) {
		t.Fatalf("unexpected OGV: %+v %v", resV, err)
	}
}

func TestWAVAndAVIRIFF(t *testing.T) {
	le := binary.LittleEndian
	chunk := func(id string, body []byte) []byte {
		out := append([]byte(id), le.AppendUint32(nil, uint32(len(body)))...)
		out = append(out, body...)
		if len(body)%2 == 1 {
			out = append(out, 0)
		}
		return out
	}
	// WAV: PCM 16-bit 44100 Hz stereo, 176400 bytes/sec, 352800 data bytes = 2000ms
	fmtChunk := make([]byte, 16)
	le.PutUint16(fmtChunk[0:2], 1)
	le.PutUint16(fmtChunk[2:4], 2)
	le.PutUint32(fmtChunk[4:8], 44100)
	le.PutUint32(fmtChunk[8:12], 176400)
	le.PutUint16(fmtChunk[12:14], 4)
	le.PutUint16(fmtChunk[14:16], 16)
	infoList := append([]byte("INFO"), bytes.Join([][]byte{chunk("INAM", []byte("Studio Take\x00")), chunk("IART", []byte("Jazz Trio\x00"))}, nil)...)
	wavBody := bytes.Join([][]byte{[]byte("WAVE"), chunk("fmt ", fmtChunk), chunk("data", make([]byte, 352800)), chunk("LIST", infoList)}, nil)
	wav := append([]byte("RIFF"), le.AppendUint32(nil, uint32(len(wavBody)))...)
	wav = append(wav, wavBody...)

	b := DefaultBudget()
	b.MaxSourceBytes = 4096 // proves 352 KiB data chunk was skipped!
	res, err := sampleFixtureBytes(t, "take.wav", wav, b)
	if err != nil || res.MimeType != "audio/wav" || res.Facts["title"] != "Studio Take" ||
		res.Facts["artist"] != "Jazz Trio" || res.Facts["duration_ms"] != uint64(2000) || res.Facts["bit_depth"] != uint32(16) {
		t.Fatalf("unexpected WAV: %+v %v", res, err)
	}

	// AVI: 640x480, 30fps (33333 us), 90 frames (~3000ms), XVID + MP3
	avih := make([]byte, 56)
	le.PutUint32(avih[0:4], 33333)
	le.PutUint32(avih[16:20], 90)
	le.PutUint32(avih[32:36], 640)
	le.PutUint32(avih[36:40], 480)
	vStrh := make([]byte, 56)
	copy(vStrh[0:4], "vids")
	copy(vStrh[4:8], "XVID")
	aStrh := make([]byte, 56)
	copy(aStrh[0:4], "auds")
	aStrf := make([]byte, 16)
	le.PutUint16(aStrf[0:2], 0x0055) // MP3
	le.PutUint16(aStrf[2:4], 2)
	le.PutUint32(aStrf[4:8], 48000)
	hdrl := append([]byte("hdrl"), bytes.Join([][]byte{
		chunk("avih", avih),
		chunk("LIST", append([]byte("strl"), chunk("strh", vStrh)...)),
		chunk("LIST", append([]byte("strl"), bytes.Join([][]byte{chunk("strh", aStrh), chunk("strf", aStrf)}, nil)...)),
	}, nil)...)
	aviBody := bytes.Join([][]byte{[]byte("AVI "), chunk("LIST", hdrl), chunk("LIST", append([]byte("movi"), make([]byte, 200000)...)), chunk("LIST", infoList)}, nil)
	avi := append([]byte("RIFF"), le.AppendUint32(nil, uint32(len(aviBody)))...)
	avi = append(avi, aviBody...)

	resA, err := sampleFixtureBytes(t, "home.avi", avi, b)
	if err != nil || resA.Method != "avi_metadata" || resA.MimeType != "video/x-msvideo" ||
		resA.Facts["width"] != uint32(640) || resA.Facts["height"] != uint32(480) ||
		resA.Facts["video_codec"] != "XVID" || resA.Facts["audio_codec"] != "mp3" ||
		resA.Facts["title"] != "Studio Take" {
		t.Fatalf("unexpected AVI: %+v %v", resA, err)
	}
}

func TestAIFFAndASFAndExtraAudio(t *testing.T) {
	be := binary.BigEndian
	le := binary.LittleEndian

	// AIFF: 44100 Hz (0x400E AC44 0000 0000 0000), 2 ch, 16-bit, 88200 frames (2000ms)
	comm := make([]byte, 18)
	be.PutUint16(comm[0:2], 2)
	be.PutUint32(comm[2:6], 88200)
	be.PutUint16(comm[6:8], 16)
	copy(comm[8:18], []byte{0x40, 0x0e, 0xac, 0x44, 0, 0, 0, 0, 0, 0})
	aiffBody := bytes.Join([][]byte{
		[]byte("AIFF"),
		append([]byte("COMM"), append(be.AppendUint32(nil, 18), comm...)...),
		append([]byte("NAME"), append(be.AppendUint32(nil, 4), []byte("Demo")...)...),
	}, nil)
	aiff := append([]byte("FORM"), append(be.AppendUint32(nil, uint32(len(aiffBody))), aiffBody...)...)
	res, err := sampleFixtureBytes(t, "sound.aiff", aiff, DefaultBudget())
	if err != nil || res.MimeType != "audio/aiff" || res.Facts["sample_rate_hz"] != uint32(44100) ||
		res.Facts["duration_ms"] != uint64(2000) || res.Facts["title"] != "Demo" {
		t.Fatalf("unexpected AIFF: %+v %v", res, err)
	}

	// ASF WMA
	asfObj := func(guid, body []byte) []byte {
		out := append([]byte(nil), guid...)
		out = append(out, le.AppendUint64(nil, uint64(24+len(body)))...)
		return append(out, body...)
	}
	fp := make([]byte, 80)
	le.PutUint64(fp[40:48], 50_000_000) // 5 seconds
	sp := make([]byte, 54+16)
	copy(sp[:16], asfAudioMediaGUID)
	le.PutUint32(sp[40:44], 16)
	le.PutUint16(sp[54:56], 0x0161) // WMA
	le.PutUint16(sp[56:58], 2)
	le.PutUint32(sp[58:62], 44100)
	le.PutUint32(sp[62:66], 16000) // 128 kbps
	titleU16 := []byte{'S', 0, 'o', 0, 'n', 0, 'g', 0, 0, 0}
	cd := make([]byte, 10+len(titleU16))
	le.PutUint16(cd[0:2], uint16(len(titleU16)))
	copy(cd[10:], titleU16)
	subObjs := bytes.Join([][]byte{asfObj(asfFilePropsGUID, fp), asfObj(asfStreamPropsGUID, sp), asfObj(asfContentDescGUID, cd)}, nil)
	asfHdr := append([]byte(nil), asfHeaderGUID...)
	asfHdr = append(asfHdr, le.AppendUint64(nil, uint64(30+len(subObjs)))...)
	asfHdr = append(asfHdr, le.AppendUint32(nil, 3)...)
	asfHdr = append(asfHdr, 1, 2)
	wma := append(asfHdr, subObjs...)
	resWMA, err := sampleFixtureBytes(t, "legacy.wma", wma, DefaultBudget())
	if err != nil || resWMA.MimeType != "audio/x-ms-wma" || resWMA.Facts["title"] != "Song" ||
		resWMA.Facts["duration_ms"] != uint64(5000) || resWMA.Facts["audio_codec"] != "wma" {
		t.Fatalf("unexpected WMA: %+v %v", resWMA, err)
	}

	// Encrypted ASF rejected
	encSub := asfObj(asfEncryptGUID, make([]byte, 8))
	encHdr := append([]byte(nil), asfHeaderGUID...)
	encHdr = append(encHdr, le.AppendUint64(nil, uint64(30+len(encSub)))...)
	encHdr = append(encHdr, le.AppendUint32(nil, 1)...)
	encHdr = append(encHdr, 1, 2)
	if _, err := sampleFixtureBytes(t, "drm.wma", append(encHdr, encSub...), DefaultBudget()); err != ErrEncryptedFile {
		t.Fatalf("expected ErrEncryptedFile for DRM ASF, got %v", err)
	}

	// WavPack + APEv2 tail
	wv := make([]byte, 32)
	copy(wv[:4], "wvpk")
	le.PutUint32(wv[12:16], 44100*3)   // 3s
	le.PutUint32(wv[24:28], (9<<23)|1) // 44100 Hz (idx 9), 16-bit (1 -> 2 bytes), stereo
	apeItem := append(le.AppendUint32(nil, 9), le.AppendUint32(nil, 0)...)
	apeItem = append(apeItem, "Title\x00"...)
	apeItem = append(apeItem, "WV Master"...)
	apeFooter := make([]byte, 32)
	copy(apeFooter[:8], "APETAGEX")
	le.PutUint32(apeFooter[8:12], 2000)
	le.PutUint32(apeFooter[12:16], uint32(len(apeItem)+32))
	le.PutUint32(apeFooter[16:20], 1)
	wvData := bytes.Join([][]byte{wv, apeItem, apeFooter}, nil)
	resWV, err := sampleFixtureBytes(t, "master.wv", wvData, DefaultBudget())
	if err != nil || resWV.Facts["format"] != "WavPack" || resWV.Facts["title"] != "WV Master" || resWV.Facts["duration_ms"] != uint64(3000) {
		t.Fatalf("unexpected WavPack: %+v %v", resWV, err)
	}

	// DSF + trailing ID3v2
	dsf := make([]byte, 80)
	copy(dsf[0:4], "DSD ")
	le.PutUint64(dsf[20:28], 80) // metadata offset
	copy(dsf[28:32], "fmt ")
	le.PutUint32(dsf[52:56], 2)
	le.PutUint32(dsf[56:60], 2822400) // DSD64
	le.PutUint32(dsf[60:64], 1)
	le.PutUint64(dsf[64:72], 2822400*4) // 4s
	dsfID3 := makeID3v23(struct {
		id   string
		body []byte
	}{"TIT2", append([]byte{3}, "DSD Recording"...)})
	resDSF, err := sampleFixtureBytes(t, "hi.dsf", append(dsf, dsfID3...), DefaultBudget())
	if err != nil || resDSF.Facts["format"] != "DSF" || resDSF.Facts["title"] != "DSD Recording" || resDSF.Facts["duration_ms"] != uint64(4000) {
		t.Fatalf("unexpected DSF: %+v %v", resDSF, err)
	}

	// CAF
	desc := make([]byte, 32)
	be.PutUint64(desc[0:8], math.Float64bits(48000))
	copy(desc[8:12], "alac")
	be.PutUint32(desc[24:28], 2)
	be.PutUint32(desc[28:32], 24)
	caf := append([]byte("caff\x00\x01\x00\x00desc"), be.AppendUint64(nil, 32)...)
	caf = append(caf, desc...)
	resCAF, err := sampleFixtureBytes(t, "loop.caf", caf, DefaultBudget())
	if err != nil || resCAF.Facts["format"] != "CAF" || resCAF.Facts["audio_codec"] != "alac" || resCAF.Facts["bit_depth"] != uint32(24) {
		t.Fatalf("unexpected CAF: %+v %v", resCAF, err)
	}
}

func TestMPEGTSAndTypeScriptDisambiguationAndFLV(t *testing.T) {
	// TypeScript .ts file MUST remain plain text, never misclassified as MPEG-TS
	tsCode := []byte("export interface Config {\n  host: string;\n  port: number;\n}\n")
	resCode, err := sampleFixtureBytes(t, "config.ts", tsCode, DefaultBudget())
	if err != nil || resCode.Method == "mpegts_metadata" || !strings.Contains(resCode.Text, "interface Config") {
		t.Fatalf("TypeScript .ts misclassified: %+v %v", resCode, err)
	}

	// Synthetic 188-byte MPEG-TS with PAT -> PMT (H.264 + AC-3 eng) + PCR duration
	pkt := func(pid uint16, pusi bool, payload []byte) []byte {
		p := make([]byte, 188)
		p[0] = 0x47
		p[1] = byte(pid>>8) & 0x1f
		if pusi {
			p[1] |= 0x40
		}
		p[2] = byte(pid)
		p[3] = 0x10 // payload only
		copy(p[4:], payload)
		return p
	}
	// PAT pointing program 1 -> PMT PID 0x0100
	pat := []byte{0x00, 0x00, 0xb0, 0x0d, 0x00, 0x01, 0xc1, 0x00, 0x00, 0x00, 0x01, 0xe1, 0x00, 0, 0, 0, 0}
	// PMT with H.264 (0x1B) and AC-3 (0x81) with ISO-639 'eng' descriptor (0x0a 0x04 'e','n','g',0)
	pmt := []byte{
		0x00, 0x02, 0xb0, 0x1d, 0x00, 0x01, 0xc1, 0x00, 0x00, 0xe1, 0x01, 0xf0, 0x00,
		0x1b, 0xe1, 0x01, 0xf0, 0x00,
		0x81, 0xe1, 0x02, 0xf0, 0x06, 0x0a, 0x04, 'e', 'n', 'g', 0x00,
		0, 0, 0, 0,
	}
	pcrPkt := func(base uint64) []byte {
		p := make([]byte, 188)
		p[0] = 0x47
		p[1], p[2] = 0x01, 0x01
		p[3] = 0x20 // adaptation only
		p[4] = 7
		p[5] = 0x10 // PCR flag
		p[6] = byte(base >> 25)
		p[7] = byte(base >> 17)
		p[8] = byte(base >> 9)
		p[9] = byte(base >> 1)
		p[10] = byte((base & 1) << 7)
		return p
	}
	tsData := bytes.Join([][]byte{pkt(0, true, pat), pkt(0x0100, true, pmt), pcrPkt(90000), pcrPkt(90000 * 11)}, nil)
	resTS, err := sampleFixtureBytes(t, "recording.ts", tsData, DefaultBudget())
	if err != nil || resTS.Method != "mpegts_metadata" || resTS.MimeType != "video/mp2t" ||
		resTS.Facts["video_codec"] != "h264" || resTS.Facts["audio_codec"] != "ac3" ||
		resTS.Facts["duration_ms"] != uint64(10000) || !slices.Equal(resTS.Facts["languages"].([]string), []string{"eng"}) {
		t.Fatalf("unexpected MPEG-TS: %+v %v", resTS, err)
	}

	// FLV with onMetaData
	amfStr := func(s string) []byte {
		return append(binary.BigEndian.AppendUint16(nil, uint16(len(s))), s...)
	}
	amfNum := func(k string, v float64) []byte {
		return append(append(amfStr(k), 0), binary.BigEndian.AppendUint64(nil, math.Float64bits(v))...)
	}
	meta := bytes.Join([][]byte{
		{2}, amfStr("onMetaData"), {8, 0, 0, 0, 4},
		amfNum("duration", 12.5),
		amfNum("width", 1280),
		amfNum("height", 720),
		amfNum("videocodecid", 7),
		{0, 0, 9},
	}, nil)
	tagHdr := []byte{18, byte(len(meta) >> 16), byte(len(meta) >> 8), byte(len(meta)), 0, 0, 0, 0, 0, 0, 0}
	flv := bytes.Join([][]byte{[]byte("FLV\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00"), tagHdr, meta, {0, 0, 0, 0}}, nil)
	resFLV, err := sampleFixtureBytes(t, "clip.flv", flv, DefaultBudget())
	if err != nil || resFLV.Method != "flv_metadata" || resFLV.Facts["width"] != uint32(1280) ||
		resFLV.Facts["height"] != uint32(720) || resFLV.Facts["video_codec"] != "h264" || resFLV.Facts["duration_ms"] != uint64(12500) {
		t.Fatalf("unexpected FLV: %+v %v", resFLV, err)
	}
}

func TestHEIFEXIFAndRAWAndJXLAndSidecars(t *testing.T) {
	be := binary.BigEndian
	box := func(kind string, payload []byte) []byte {
		b := be.AppendUint32(nil, uint32(8+len(payload)))
		b = append(b, kind...)
		return append(b, payload...)
	}

	// 1. HEIC with embedded EXIF via iinf + iloc
	exifTIFF := testPhotoEXIF(binary.LittleEndian)
	exifItem := append([]byte{0, 0, 0, 0}, exifTIFF...)
	ftyp := box("ftyp", []byte("heic\x00\x00\x00\x00"))
	prop := box("ispe", be.AppendUint32(be.AppendUint32(make([]byte, 4), 4032), 3024))
	ipco := box("ipco", prop)
	ipma := box("ipma", []byte{0, 0, 0, 0, 0, 0, 0, 1, 0, 1, 1, 0x81})
	pitm := box("pitm", []byte{0, 0, 0, 0, 0, 1})
	infe := box("infe", []byte{2, 0, 0, 0, 0, 2, 0, 0, 'E', 'x', 'i', 'f', 0})
	iinf := box("iinf", append([]byte{0, 0, 0, 0, 0, 1}, infe...))
	// Compute iloc offset dynamically after measuring meta
	makeHEIC := func(exifOff uint32) []byte {
		iloc := box("iloc", bytes.Join([][]byte{
			{0, 0, 0, 0, 0x44, 0x00, 0, 1}, // ver=0, offSize=4, lenSize=4, itemCount=1
			{0, 2, 0, 0, 0, 1},             // itemID=2, dataRef=0, extCount=1
			be.AppendUint32(nil, exifOff),
			be.AppendUint32(nil, uint32(len(exifItem))),
		}, nil))
		meta := box("meta", bytes.Join([][]byte{make([]byte, 4), pitm, box("iprp", append(ipco, ipma...)), iinf, iloc}, nil))
		return bytes.Join([][]byte{ftyp, meta, exifItem}, nil)
	}
	probe := makeHEIC(0)
	heic := makeHEIC(uint32(len(probe) - len(exifItem)))
	resH, err := sampleFixtureBytes(t, "IMG_5555.heic", heic, DefaultBudget())
	if err != nil || resH.Facts["width"] != 4032 || resH.Facts["camera_make"] != "ABC" || resH.Facts["camera_model"] != "Lens 500" || resH.Facts["title"] != "Bay" {
		t.Fatalf("unexpected HEIC EXIF: %+v %v", resH, err)
	}

	// 2. Camera RAW (DNG) with EXIF + pure-Go embedded JPEG preview!
	embeddedJPG := encodedFixture(t, "jpeg", 160, 120)
	le := binary.LittleEndian
	// Build minimal TIFF DNG with Make, Model, ImageWidth/Length, JPEGInterchangeFormat/Length
	dng := make([]byte, 8+2+6*12+4)
	copy(dng[0:4], "II\x2a\x00")
	le.PutUint32(dng[4:8], 8)
	le.PutUint16(dng[8:10], 6)
	putEnt := func(idx int, tag, kind uint16, cnt, val uint32) {
		o := 10 + idx*12
		le.PutUint16(dng[o:], tag)
		le.PutUint16(dng[o+2:], kind)
		le.PutUint32(dng[o+4:], cnt)
		le.PutUint32(dng[o+8:], val)
	}
	makeOff := uint32(len(dng))
	dng = append(dng, "Canon\x00"...)
	modelOff := uint32(len(dng))
	dng = append(dng, "EOS R5\x00"...)
	jpgOff := uint32(len(dng))
	dng = append(dng, embeddedJPG...)
	putEnt(0, 0x0100, 4, 1, 8192)
	putEnt(1, 0x0101, 4, 1, 5464)
	putEnt(2, 0x010f, 2, 6, makeOff)
	putEnt(3, 0x0110, 2, 7, modelOff)
	putEnt(4, 0x0201, 4, 1, jpgOff)
	putEnt(5, 0x0202, 4, 1, uint32(len(embeddedJPG)))

	bMeta := DefaultBudget()
	bMeta.ImageMetadataOnly = true
	resDNG, err := sampleFixtureBytes(t, "IMG_0001.dng", dng, bMeta)
	if err != nil || resDNG.Method != "raw_metadata" || resDNG.Facts["format"] != "DNG" ||
		resDNG.Facts["camera_make"] != "Canon" || resDNG.Facts["camera_model"] != "EOS R5" ||
		resDNG.Facts["width"] != 8192 || len(resDNG.ImageJPEG) != 0 {
		t.Fatalf("unexpected DNG metadata: %+v %v", resDNG, err)
	}
	resDNGPrev, err := sampleFixtureBytes(t, "IMG_0001.dng", dng, DefaultBudget())
	if err != nil || resDNGPrev.Method != "image_preview" || len(resDNGPrev.ImageJPEG) == 0 {
		t.Fatalf("expected pure-Go embedded JPEG preview for DNG: %+v %v", resDNGPrev, err)
	}

	// 3. JPEG XL bare codestream (div8=1: h=(15+1)*8=128, ratio=1 -> w=128)
	// Bits LSB-first: div8=1 (1 bit), h_minus_1=15 (01111 = 5 bits), ratio=1 (001 = 3 bits) => 0b001011111 => [0x5f, 0x00]
	jxl := []byte{0xff, 0x0a, 0x5f, 0x00, 0x00, 0x00}
	resJXL, err := sampleFixtureBytes(t, "pic.jxl", jxl, DefaultBudget())
	if err != nil || resJXL.MimeType != "image/jxl" || resJXL.Facts["width"] != 128 || resJXL.Facts["height"] != 128 {
		t.Fatalf("unexpected JXL: %+v %v", resJXL, err)
	}

	// 4. Kodi/Jellyfin .nfo sidecar
	nfo := []byte(`<?xml version="1.0" encoding="utf-8"?>
<movie>
  <title>The Lighthouse</title>
  <year>2019</year>
  <genre>Drama</genre>
  <genre>Horror</genre>
  <director>Robert Eggers</director>
  <actor><name>Willem Dafoe</name></actor>
  <plot>Two lighthouse keepers try to maintain their sanity on a remote New England island.</plot>
</movie>`)
	resNFO, err := sampleFixtureBytes(t, "movie.nfo", nfo, DefaultBudget())
	if err != nil || resNFO.Method != "nfo_metadata" || resNFO.Facts["title"] != "The Lighthouse" ||
		resNFO.Facts["date"] != "2019" || !strings.Contains(resNFO.Text, "Robert Eggers") {
		t.Fatalf("unexpected NFO: %+v %v", resNFO, err)
	}

	// 5. Lightroom .xmp sidecar
	xmp := []byte(`<x:xmpmeta xmlns:x="adobe:ns:meta/">
<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"
         xmlns:dc="http://purl.org/dc/elements/1.1/"
         xmlns:tiff="http://ns.adobe.com/tiff/1.0/"
         xmlns:aux="http://ns.adobe.com/exif/1.0/aux/">
  <rdf:Description tiff:Make="Sony" tiff:Model="ILCE-7M4" aux:Lens="FE 35mm F1.4 GM">
    <dc:title><rdf:Alt><rdf:li xml:lang="x-default">Sunset Pier</rdf:li></rdf:Alt></dc:title>
    <dc:subject><rdf:Bag><rdf:li>ocean</rdf:li><rdf:li>golden hour</rdf:li></rdf:Bag></dc:subject>
  </rdf:Description>
</rdf:RDF></x:xmpmeta>`)
	resXMP, err := sampleFixtureBytes(t, "DSC0001.xmp", xmp, DefaultBudget())
	if err != nil || resXMP.Method != "xmp_metadata" || resXMP.Facts["title"] != "Sunset Pier" ||
		resXMP.Facts["camera_make"] != "Sony" || resXMP.Facts["lens_model"] != "FE 35mm F1.4 GM" ||
		!slices.Equal(resXMP.Facts["subjects"].([]string), []string{"ocean", "golden hour"}) {
		t.Fatalf("unexpected XMP: %+v %v", resXMP, err)
	}
}
