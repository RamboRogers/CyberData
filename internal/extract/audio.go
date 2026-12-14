// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

func formatTrackNumber(num, total uint16) string {
	if num == 0 {
		return ""
	}
	if total > 0 {
		return fmt.Sprintf("%d/%d", num, total)
	}
	return strconv.Itoa(int(num))
}

// Standard ID3v1 + Winamp genre table (0..147).
var id3v1Genres = [...]string{
	"Blues", "Classic Rock", "Country", "Dance", "Disco", "Funk", "Grunge", "Hip-Hop",
	"Jazz", "Metal", "New Age", "Oldies", "Other", "Pop", "R&B", "Rap",
	"Reggae", "Rock", "Techno", "Industrial", "Alternative", "Ska", "Death Metal", "Pranks",
	"Soundtrack", "Euro-Techno", "Ambient", "Trip-Hop", "Vocal", "Jazz+Funk", "Fusion", "Trance",
	"Classical", "Instrumental", "Acid", "House", "Game", "Sound Clip", "Gospel", "Noise",
	"AlternRock", "Bass", "Soul", "Punk", "Space", "Meditative", "Instrumental Pop", "Instrumental Rock",
	"Ethnic", "Gothic", "Darkwave", "Techno-Industrial", "Electronic", "Pop-Folk", "Eurodance", "Dream",
	"Southern Rock", "Comedy", "Cult", "Gangsta", "Top 40", "Christian Rap", "Pop/Funk", "Jungle",
	"Native American", "Cabaret", "New Wave", "Psychedelic", "Rave", "Showtunes", "Trailer", "Lo-Fi",
	"Tribal", "Acid Punk", "Acid Jazz", "Polka", "Retro", "Musical", "Rock & Roll", "Hard Rock",
	"Folk", "Folk-Rock", "National Folk", "Swing", "Fast Fusion", "Bebop", "Latin", "Revival",
	"Celtic", "Bluegrass", "Avantgarde", "Gothic Rock", "Progressive Rock", "Psychedelic Rock", "Symphonic Rock", "Slow Rock",
	"Big Band", "Chorus", "Easy Listening", "Acoustic", "Humour", "Speech", "Chanson", "Opera",
	"Chamber Music", "Sonata", "Symphony", "Booty Bass", "Primus", "Porn Groove", "Satire", "Slow Jam",
	"Club", "Tango", "Samba", "Folklore", "Ballad", "Power Ballad", "Rhythmic Soul", "Freestyle",
	"Duet", "Punk Rock", "Drum Solo", "A Cappella", "Euro-House", "Dance Hall", "Goa", "Drum & Bass",
	"Club-House", "Hardcore", "Terror", "Indie", "BritPop", "Negerpunk", "Polsk Punk", "Beat",
	"Christian Gangsta Rap", "Heavy Metal", "Black Metal", "Crossover", "Contemporary Christian", "Christian Rock",
	"Merengue", "Salsa", "Thrash Metal", "Anime", "JPop", "Synthpop",
}

func id3v1GenreName(idx int) string {
	if idx >= 0 && idx < len(id3v1Genres) {
		return id3v1Genres[idx]
	}
	return ""
}

func normalizeID3Genre(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	// Handle "(17)" or "(17)Rock" or bare "17"
	if strings.HasPrefix(raw, "(") {
		if end := strings.IndexByte(raw, ')'); end > 1 {
			if n, err := strconv.Atoi(raw[1:end]); err == nil {
				rest := strings.TrimSpace(raw[end+1:])
				if rest != "" {
					return rest
				}
				if name := id3v1GenreName(n); name != "" {
					return name
				}
			}
		}
	}
	if n, err := strconv.Atoi(raw); err == nil {
		if name := id3v1GenreName(n); name != "" {
			return name
		}
	}
	return raw
}

func decodeLatin1(b []byte) string {
	b = bytes.TrimRight(b, "\x00")
	var out strings.Builder
	out.Grow(len(b))
	for _, c := range b {
		out.WriteRune(rune(c))
	}
	return mediaString([]byte(out.String()))
}

func decodeUTF16(b []byte, bigEndian bool) string {
	if len(b) >= 2 {
		if b[0] == 0xff && b[1] == 0xfe {
			bigEndian = false
			b = b[2:]
		} else if b[0] == 0xfe && b[1] == 0xff {
			bigEndian = true
			b = b[2:]
		}
	}
	if len(b) < 2 {
		return ""
	}
	// Trim trailing UTF-16 NUL code units
	for len(b) >= 2 && b[len(b)-2] == 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-2]
	}
	if len(b)%2 != 0 {
		b = b[:len(b)-1]
	}
	units := make([]uint16, len(b)/2)
	for i := range units {
		if bigEndian {
			units[i] = binary.BigEndian.Uint16(b[i*2:])
		} else {
			units[i] = binary.LittleEndian.Uint16(b[i*2:])
		}
	}
	// Stop at first embedded NUL (multi-value ID3v2.4 frames: keep primary value)
	for i, u := range units {
		if u == 0 {
			units = units[:i]
			break
		}
	}
	return mediaString([]byte(string(utf16.Decode(units))))
}

func decodeID3Text(frame []byte) string {
	if len(frame) < 2 {
		return ""
	}
	enc := frame[0]
	payload := frame[1:]
	switch enc {
	case 0: // ISO-8859-1
		if i := bytes.IndexByte(payload, 0); i >= 0 {
			payload = payload[:i]
		}
		return decodeLatin1(payload)
	case 1: // UTF-16 with BOM
		return decodeUTF16(payload, false)
	case 2: // UTF-16BE without BOM
		return decodeUTF16(payload, true)
	case 3: // UTF-8
		if i := bytes.IndexByte(payload, 0); i >= 0 {
			payload = payload[:i]
		}
		return mediaString(payload)
	}
	return ""
}

func synchsafeUint32(b []byte) (uint32, bool) {
	if len(b) < 4 || (b[0]|b[1]|b[2]|b[3])&0x80 != 0 {
		return 0, false
	}
	return uint32(b[0])<<21 | uint32(b[1])<<14 | uint32(b[2])<<7 | uint32(b[3]), true
}

func undoUnsync(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		out = append(out, b[i])
		if b[i] == 0xff && i+1 < len(b) && b[i+1] == 0x00 {
			i++
		}
	}
	return out
}

// parseID3v2At reads an ID3v2.2/2.3/2.4 tag starting at offset.
// It seeks past APIC/PIC artwork and untrusted/private frames without reading them.
// Returns the total byte span of the ID3v2 tag (0 if none at offset).
func parseID3v2At(mr *MeteredReaderAt, offset, limitEnd int64, facts mediaFacts) (int64, error) {
	if limitEnd <= 0 || limitEnd > mr.Size() {
		limitEnd = mr.Size()
	}
	if limitEnd-offset < 10 {
		return 0, nil
	}
	var hdr [10]byte
	if _, err := mr.ReadAt(hdr[:], offset); err != nil {
		return 0, err
	}
	if hdr[0] != 'I' || hdr[1] != 'D' || hdr[2] != '3' {
		return 0, nil
	}
	ver := hdr[3]
	if ver < 2 || ver > 4 || hdr[4] == 0xff {
		return 0, nil
	}
	tagSize, ok := synchsafeUint32(hdr[6:10])
	if !ok {
		return 0, nil
	}
	flags := hdr[5]
	footerSize := int64(0)
	if ver == 4 && flags&0x10 != 0 {
		footerSize = 10
	}
	totalSpan := int64(10) + int64(tagSize) + footerSize
	tagEnd := offset + 10 + int64(tagSize)
	if tagEnd > limitEnd {
		tagEnd = limitEnd
	}
	pos := offset + 10
	// Skip extended header in v2.3 / v2.4
	if (ver == 3 || ver == 4) && flags&0x40 != 0 && tagEnd-pos >= 4 {
		var extHdr [4]byte
		if _, err := mr.ReadAt(extHdr[:], pos); err != nil {
			return totalSpan, err
		}
		var extSize int64
		if ver == 4 {
			s, ok := synchsafeUint32(extHdr[:])
			if !ok {
				return totalSpan, nil
			}
			extSize = int64(s)
		} else {
			extSize = 4 + int64(binary.BigEndian.Uint32(extHdr[:]))
		}
		if extSize < 4 || pos+extSize > tagEnd {
			return totalSpan, nil
		}
		pos += extSize
	}

	tagUnsync := flags&0x80 != 0 && ver < 4
	if tagUnsync && tagEnd-pos <= 256<<10 {
		// In v2.2/v2.3, tag-level unsync applies before frame headers.
		// Only decode in memory if bounded (<=256 KiB); otherwise skip safely.
		raw := make([]byte, tagEnd-pos)
		if _, err := mr.ReadAt(raw, pos); err != nil {
			return totalSpan, err
		}
		parseID3v2FramesBuf(undoUnsync(raw), ver, facts)
		return totalSpan, nil
	}

	frameHdrLen := int64(10)
	if ver == 2 {
		frameHdrLen = 6
	}
	for frames := 0; pos+frameHdrLen <= tagEnd && frames < 256; frames++ {
		var fh [10]byte
		if _, err := mr.ReadAt(fh[:frameHdrLen], pos); err != nil {
			return totalSpan, err
		}
		if fh[0] == 0 {
			break // padding reached
		}
		var id string
		var fsize int64
		var fflags uint16
		if ver == 2 {
			id = string(fh[:3])
			fsize = int64(fh[3])<<16 | int64(fh[4])<<8 | int64(fh[5])
		} else {
			id = string(fh[:4])
			if ver == 4 {
				s, ok := synchsafeUint32(fh[4:8])
				if !ok {
					// Some writers erroneously write non-synchsafe sizes in v2.4
					s = binary.BigEndian.Uint32(fh[4:8])
				}
				fsize = int64(s)
			} else {
				fsize = int64(binary.BigEndian.Uint32(fh[4:8]))
			}
			fflags = binary.BigEndian.Uint16(fh[8:10])
		}
		pos += frameHdrLen
		if fsize <= 0 || fsize > tagEnd-pos {
			break
		}
		frameEnd := pos + fsize
		if id == "APIC" || id == "PIC" {
			facts["has_cover_art"] = true
			pos = frameEnd
			continue
		}
		key := id3FrameKey(id)
		// Skip encrypted/compressed frames and non-allowlisted frames
		if key == "" || fsize > 4096 || (ver == 3 && fflags&0x00c0 != 0) || (ver == 4 && fflags&0x000c != 0) {
			pos = frameEnd
			continue
		}
		buf := make([]byte, fsize)
		if _, err := mr.ReadAt(buf, pos); err != nil {
			return totalSpan, err
		}
		pos = frameEnd
		if ver == 4 {
			if fflags&0x0001 != 0 && len(buf) >= 4 { // data length indicator
				buf = buf[4:]
			}
			if fflags&0x0002 != 0 || flags&0x80 != 0 {
				buf = undoUnsync(buf)
			}
		}
		applyID3Frame(key, decodeID3Text(buf), facts)
	}
	return totalSpan, nil
}

func parseID3v2FramesBuf(buf []byte, ver byte, facts mediaFacts) {
	hdrLen := 10
	if ver == 2 {
		hdrLen = 6
	}
	pos := 0
	for frames := 0; pos+hdrLen <= len(buf) && frames < 256; frames++ {
		if buf[pos] == 0 {
			break
		}
		var id string
		var fsize int
		if ver == 2 {
			id = string(buf[pos : pos+3])
			fsize = int(buf[pos+3])<<16 | int(buf[pos+4])<<8 | int(buf[pos+5])
		} else {
			id = string(buf[pos : pos+4])
			fsize = int(binary.BigEndian.Uint32(buf[pos+4 : pos+8]))
		}
		pos += hdrLen
		if fsize <= 0 || fsize > len(buf)-pos {
			break
		}
		if id == "APIC" || id == "PIC" {
			facts["has_cover_art"] = true
		} else if key := id3FrameKey(id); key != "" && fsize <= 4096 {
			applyID3Frame(key, decodeID3Text(buf[pos:pos+fsize]), facts)
		}
		pos += fsize
	}
}

func id3FrameKey(id string) string {
	switch id {
	case "TIT2", "TT2":
		return "title"
	case "TPE1", "TP1":
		return "artist"
	case "TPE2", "TP2":
		return "album_artist"
	case "TALB", "TAL":
		return "album"
	case "TCON", "TCO":
		return "genre"
	case "TDRC", "TYER", "TYE", "TDOR":
		return "date"
	case "TRCK", "TRK":
		return "track_number"
	case "TPOS", "TPA":
		return "disc_number"
	case "TCOM", "TCM":
		return "composer"
	}
	return ""
}

func applyID3Frame(key, value string, facts mediaFacts) {
	if value == "" {
		return
	}
	if key == "genre" {
		value = normalizeID3Genre(value)
	}
	facts.setTag(key, value)
}

func parseID3v1Tail(mr *MeteredReaderAt, facts mediaFacts) int64 {
	if mr.Size() < 128 {
		return 0
	}
	var tail [128]byte
	if _, err := mr.ReadAt(tail[:], mr.Size()-128); err != nil {
		return 0
	}
	if string(tail[:3]) != "TAG" {
		return 0
	}
	facts.setTag("title", decodeLatin1(tail[3:33]))
	facts.setTag("artist", decodeLatin1(tail[33:63]))
	facts.setTag("album", decodeLatin1(tail[63:93]))
	facts.setTag("date", decodeLatin1(tail[93:97]))
	// ID3v1.1 stores track number at byte 126 when byte 125 is 0
	if tail[125] == 0 && tail[126] > 0 {
		facts.setTag("track_number", strconv.Itoa(int(tail[126])))
	}
	if g := id3v1GenreName(int(tail[127])); g != "" {
		facts.setTag("genre", g)
	}
	return 128
}

// parseVorbisComments reads standard Vorbis comments (shared by FLAC, Ogg Vorbis, Ogg Opus).
func parseVorbisComments(data []byte, facts mediaFacts) {
	if len(data) < 8 {
		return
	}
	le := binary.LittleEndian
	vendorLen := int(le.Uint32(data[:4]))
	pos := 4 + vendorLen
	if vendorLen < 0 || pos+4 > len(data) {
		return
	}
	count := int(le.Uint32(data[pos : pos+4]))
	pos += 4
	if count > 256 {
		count = 256
	}
	for range count {
		if pos+4 > len(data) {
			break
		}
		n := int(le.Uint32(data[pos : pos+4]))
		pos += 4
		if n < 0 || n > len(data)-pos {
			break
		}
		entry := data[pos : pos+n]
		pos += n
		if n > 1024 {
			continue
		}
		eq := bytes.IndexByte(entry, '=')
		if eq <= 0 || eq >= len(entry)-1 {
			continue
		}
		rawKey := strings.ToLower(string(entry[:eq]))
		if rawKey == "metadata_block_picture" {
			facts["has_cover_art"] = true
			continue
		}
		if key := mediaTag(rawKey); key != "" {
			if val := mediaString(entry[eq+1:]); val != "" {
				facts.setTag(key, val)
			}
		}
	}
}

// readAPEv2Tail reads an optional APEv2 tag at the end of WavPack, Monkey's Audio, Musepack, or MP3.
func readAPEv2Tail(mr *MeteredReaderAt, facts mediaFacts) int64 {
	size := mr.Size()
	for _, back := range []int64{32, 160} {
		if size < back {
			continue
		}
		var footer [32]byte
		if _, err := mr.ReadAt(footer[:], size-back); err != nil {
			return 0
		}
		if string(footer[:8]) != "APETAGEX" {
			continue
		}
		le := binary.LittleEndian
		tagSize := int64(le.Uint32(footer[12:16])) // includes footer, excludes optional 32-byte header
		itemCount := int(le.Uint32(footer[16:20]))
		flags := le.Uint32(footer[20:24])
		if tagSize < 32 || tagSize > 256<<10 || tagSize > size-(back-32) {
			return 0
		}
		bodySize := tagSize - 32
		bodyOff := size - back - bodySize
		if bodyOff < 0 {
			return 0
		}
		buf := make([]byte, bodySize)
		if _, err := mr.ReadAt(buf, bodyOff); err != nil {
			return 0
		}
		if itemCount > 256 {
			itemCount = 256
		}
		pos := 0
		for range itemCount {
			if pos+8 > len(buf) {
				break
			}
			valLen := int(le.Uint32(buf[pos : pos+4]))
			itemFlags := le.Uint32(buf[pos+4 : pos+8])
			pos += 8
			nul := bytes.IndexByte(buf[pos:], 0)
			if nul <= 0 {
				break
			}
			rawKey := strings.ToLower(string(buf[pos : pos+nul]))
			pos += nul + 1
			if valLen < 0 || valLen > len(buf)-pos {
				break
			}
			valBytes := buf[pos : pos+valLen]
			pos += valLen
			if strings.Contains(rawKey, "cover art") {
				facts["has_cover_art"] = true
				continue
			}
			// Item type bits 2..1 == 0 means UTF-8 text
			if (itemFlags>>1)&3 != 0 || valLen > 1024 {
				continue
			}
			if key := mediaTag(rawKey); key != "" {
				if idx := bytes.IndexByte(valBytes, 0); idx >= 0 {
					valBytes = valBytes[:idx]
				}
				facts.setTag(key, mediaString(valBytes))
			}
		}
		total := tagSize
		if flags&(1<<31) != 0 { // has header
			total += 32
		}
		return total
	}
	return 0
}

// sampleFLAC reads FLAC STREAMINFO and VORBIS_COMMENT metadata blocks while seeking past PICTURE payloads.
func sampleFLAC(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	facts := mediaFacts{"format": "FLAC"}
	pos := int64(0)
	if bytes.HasPrefix(sniff, []byte("ID3")) {
		span, err := parseID3v2At(mr, 0, mr.Size(), facts)
		if err != nil {
			return nil, err
		}
		pos = span
	}
	var magic [4]byte
	if pos+4 > mr.Size() {
		return nil, ErrUnsupportedFile
	}
	if _, err := mr.ReadAt(magic[:], pos); err != nil {
		return nil, err
	}
	if string(magic[:]) != "fLaC" {
		return nil, ErrUnsupportedFile
	}
	pos += 4

	var gotStreamInfo bool
	var durationMs uint64
	for blocks := 0; pos+4 <= mr.Size() && blocks < 128; blocks++ {
		var bh [4]byte
		if _, err := mr.ReadAt(bh[:], pos); err != nil {
			return nil, err
		}
		last := bh[0]&0x80 != 0
		kind := bh[0] & 0x7f
		length := int64(bh[1])<<16 | int64(bh[2])<<8 | int64(bh[3])
		pos += 4
		if length > mr.Size()-pos {
			return nil, ErrUnsupportedFile
		}
		switch kind {
		case 0: // STREAMINFO (34 bytes)
			if length >= 34 {
				var si [34]byte
				if _, err := mr.ReadAt(si[:], pos); err != nil {
					return nil, err
				}
				// Bytes 10..17 pack: 20-bit sample rate, 3-bit channels-1, 5-bit bps-1, 36-bit total samples
				v := binary.BigEndian.Uint64(si[10:18])
				sampleRate := uint32(v >> 44)
				channels := uint32((v>>41)&0x7) + 1
				bps := uint32((v>>36)&0x1f) + 1
				totalSamples := v & 0xfffffffff
				if sampleRate > 0 {
					gotStreamInfo = true
					if totalSamples > 0 {
						durationMs = totalSamples * 1000 / uint64(sampleRate)
						facts["duration_ms"] = durationMs
					}
					facts.setAudioParams("flac", channels, sampleRate, bps, 0)
				}
			}
		case 4: // VORBIS_COMMENT
			if length > 0 && length <= 256<<10 {
				buf := make([]byte, length)
				if _, err := mr.ReadAt(buf, pos); err != nil {
					return nil, err
				}
				parseVorbisComments(buf, facts)
			}
		case 6: // PICTURE — skip payload completely over NAS
			facts["has_cover_art"] = true
		}
		pos += length
		if last {
			break
		}
	}
	if !gotStreamInfo {
		return nil, ErrUnsupportedFile
	}
	if durationMs > 0 && mr.Size() > pos {
		audioBytes := uint64(mr.Size() - pos)
		if kbps := uint32(audioBytes * 8 / durationMs); kbps > 0 {
			facts["bitrate_kbps"] = kbps
		}
	}
	res := headerFacts("audio_metadata", "audio/flac", facts)
	res.Ranges[0].Kind = "audio header"
	return res, nil
}

// MPEG audio frame tables
var (
	mpeg1Bitrates = [3][16]uint32{
		{0, 32, 64, 96, 128, 160, 192, 224, 256, 288, 320, 352, 384, 416, 448, 0}, // Layer I
		{0, 32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384, 0},    // Layer II
		{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0},     // Layer III
	}
	mpeg2Bitrates = [3][16]uint32{
		{0, 32, 48, 56, 64, 80, 96, 112, 128, 144, 160, 176, 192, 224, 256, 0}, // Layer I
		{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0},      // Layer II
		{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0},      // Layer III
	}
	mpegSampleRates = [4][4]uint32{
		{11025, 12000, 8000, 0},  // MPEG 2.5 (verBits=0)
		{0, 0, 0, 0},             // reserved
		{22050, 24000, 16000, 0}, // MPEG 2 (verBits=2)
		{44100, 48000, 32000, 0}, // MPEG 1 (verBits=3)
	}
)

type mpegFrame struct {
	versionBits uint8 // 3=MPEG1, 2=MPEG2, 0=MPEG2.5
	layer       uint8 // 1, 2, 3
	bitrateKbps uint32
	sampleRate  uint32
	channels    uint32
	samples     uint32
	frameLen    int
}

func parseMPEGFrameHeader(b []byte) (mpegFrame, bool) {
	if len(b) < 4 || b[0] != 0xff || b[1]&0xe0 != 0xe0 {
		return mpegFrame{}, false
	}
	ver := (b[1] >> 3) & 3
	layerBits := (b[1] >> 1) & 3
	if ver == 1 || layerBits == 0 {
		return mpegFrame{}, false
	}
	layer := 4 - layerBits // 1, 2, 3
	brIdx := (b[2] >> 4) & 0x0f
	srIdx := (b[2] >> 2) & 0x03
	if brIdx == 0 || brIdx == 15 || srIdx == 3 {
		return mpegFrame{}, false
	}
	sr := mpegSampleRates[ver][srIdx]
	var br uint32
	if ver == 3 {
		br = mpeg1Bitrates[layer-1][brIdx]
	} else {
		br = mpeg2Bitrates[layer-1][brIdx]
	}
	if sr == 0 || br == 0 {
		return mpegFrame{}, false
	}
	pad := uint32((b[2] >> 1) & 1)
	chMode := (b[3] >> 6) & 3
	channels := uint32(2)
	if chMode == 3 {
		channels = 1
	}
	var samples uint32
	var frameLen int
	switch layer {
	case 1:
		samples = 384
		frameLen = int((12*br*1000/sr + pad) * 4)
	case 2:
		samples = 1152
		frameLen = int(144*br*1000/sr + pad)
	case 3:
		if ver == 3 {
			samples = 1152
			frameLen = int(144*br*1000/sr + pad)
		} else {
			samples = 576
			frameLen = int(72*br*1000/sr + pad)
		}
	}
	if frameLen < 24 {
		return mpegFrame{}, false
	}
	return mpegFrame{ver, layer, br, sr, channels, samples, frameLen}, true
}

func isMP3Signature(ext string, sniff []byte) bool {
	if bytes.HasPrefix(sniff, []byte("ID3")) {
		// ID3 can prefix MP3, FLAC, or AAC; caller distinguishes FLAC first.
		return true
	}
	if ext != "mp3" && ext != "mp2" && ext != "mp1" {
		return false
	}
	for i := 0; i+4 <= len(sniff) && i < 256; i++ {
		if f, ok := parseMPEGFrameHeader(sniff[i:]); ok {
			if i+f.frameLen+4 <= len(sniff) {
				if _, ok2 := parseMPEGFrameHeader(sniff[i+f.frameLen:]); ok2 {
					return true
				}
			} else if len(sniff) < f.frameLen+4 {
				return true
			}
		}
	}
	return false
}

func sampleMP3(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	facts := mediaFacts{"format": "MP3"}
	audioStart := int64(0)
	if bytes.HasPrefix(sniff, []byte("ID3")) {
		span, err := parseID3v2At(mr, 0, mr.Size(), facts)
		if err != nil {
			return nil, err
		}
		audioStart = span
		// Rare ID3v2-wrapped FLAC file
		if audioStart+4 <= mr.Size() {
			var probe [4]byte
			if _, err := mr.ReadAt(probe[:], audioStart); err == nil && string(probe[:]) == "fLaC" {
				return sampleFLAC(mr, sniff)
			}
		}
	}
	tailBytes := parseID3v1Tail(mr, facts)
	tailBytes += readAPEv2Tail(mr, facts)

	// Scan up to 16 KiB after ID3v2 for the first valid MPEG audio frame.
	scanLen := min(mr.Size()-audioStart, int64(16<<10))
	var first mpegFrame
	var found bool
	var frameBuf []byte
	var frameOff int
	if scanLen >= 4 {
		buf := make([]byte, scanLen)
		if _, err := mr.ReadAt(buf, audioStart); err != nil {
			return nil, err
		}
		for i := 0; i+4 <= len(buf); i++ {
			f, ok := parseMPEGFrameHeader(buf[i:])
			if !ok {
				continue
			}
			// Verify either a second sync frame follows, or a Xing/Info/VBRI header is present, or file is tiny.
			next := i + f.frameLen
			if next+4 <= len(buf) {
				if f2, ok2 := parseMPEGFrameHeader(buf[next:]); ok2 && f2.sampleRate == f.sampleRate && f2.layer == f.layer {
					first, found, frameBuf, frameOff = f, true, buf, i
					break
				}
			} else if next <= len(buf)+4 || bytes.Contains(buf[i:min(len(buf), i+256)], []byte("Xing")) ||
				bytes.Contains(buf[i:min(len(buf), i+256)], []byte("Info")) ||
				bytes.Contains(buf[i:min(len(buf), i+256)], []byte("VBRI")) {
				first, found, frameBuf, frameOff = f, true, buf, i
				break
			}
		}
	}

	if !found && facts["title"] == nil && facts["artist"] == nil && facts["album"] == nil {
		return nil, ErrUnsupportedFile
	}
	if found {
		codec := "mp3"
		switch first.layer {
		case 1:
			codec, facts["format"] = "mp1", "MP1"
		case 2:
			codec, facts["format"] = "mp2", "MP2"
		}
		audioSize := mr.Size() - audioStart - int64(frameOff) - tailBytes
		if audioSize < 0 {
			audioSize = 0
		}
		var durationMs uint64
		bitrate := first.bitrateKbps

		// Check Xing / Info VBR header inside first frame
		sideInfo := 32
		if first.versionBits == 3 {
			if first.channels == 1 {
				sideInfo = 17
			}
		} else {
			if first.channels == 1 {
				sideInfo = 9
			} else {
				sideInfo = 17
			}
		}
		xingPos := frameOff + 4 + sideInfo
		if xingPos+12 <= len(frameBuf) && (string(frameBuf[xingPos:xingPos+4]) == "Xing" || string(frameBuf[xingPos:xingPos+4]) == "Info") {
			xflags := binary.BigEndian.Uint32(frameBuf[xingPos+4 : xingPos+8])
			if xflags&1 != 0 {
				frames := uint64(binary.BigEndian.Uint32(frameBuf[xingPos+8 : xingPos+12]))
				if frames > 0 {
					durationMs = frames * uint64(first.samples) * 1000 / uint64(first.sampleRate)
					if durationMs > 0 && audioSize > 0 {
						bitrate = uint32(uint64(audioSize) * 8 / durationMs)
					}
				}
			}
		} else if vbriPos := frameOff + 36; vbriPos+18 <= len(frameBuf) && string(frameBuf[vbriPos:vbriPos+4]) == "VBRI" {
			frames := uint64(binary.BigEndian.Uint32(frameBuf[vbriPos+14 : vbriPos+18]))
			if frames > 0 {
				durationMs = frames * uint64(first.samples) * 1000 / uint64(first.sampleRate)
				if durationMs > 0 && audioSize > 0 {
					bitrate = uint32(uint64(audioSize) * 8 / durationMs)
				}
			}
		}
		if durationMs == 0 && audioSize > 0 && first.bitrateKbps > 0 {
			durationMs = uint64(audioSize) * 8 / uint64(first.bitrateKbps)
		}
		if durationMs > 0 {
			facts["duration_ms"] = durationMs
		}
		facts.setAudioParams(codec, first.channels, first.sampleRate, 0, bitrate)
	}
	res := headerFacts("audio_metadata", "audio/mpeg", facts)
	res.Ranges[0].Kind = "audio header"
	return res, nil
}

type oggPage struct {
	granule uint64
	serial  uint32
	payload []byte
	nextOff int64
}

func readOggPage(mr *MeteredReaderAt, pos int64) (oggPage, bool, error) {
	if mr.Size()-pos < 27 {
		return oggPage{}, false, nil
	}
	var hdr [27]byte
	if _, err := mr.ReadAt(hdr[:], pos); err != nil {
		return oggPage{}, false, err
	}
	if string(hdr[:4]) != "OggS" {
		return oggPage{}, false, nil
	}
	le := binary.LittleEndian
	granule := le.Uint64(hdr[6:14])
	serial := le.Uint32(hdr[14:18])
	numSegs := int(hdr[26])
	if mr.Size()-pos < int64(27+numSegs) {
		return oggPage{}, false, nil
	}
	segs := make([]byte, numSegs)
	if _, err := mr.ReadAt(segs, pos+27); err != nil {
		return oggPage{}, false, err
	}
	bodyLen := 0
	for _, s := range segs {
		bodyLen += int(s)
	}
	bodyOff := pos + 27 + int64(numSegs)
	if int64(bodyLen) > mr.Size()-bodyOff {
		return oggPage{}, false, nil
	}
	payload := make([]byte, min(bodyLen, 128<<10))
	if len(payload) > 0 {
		if _, err := mr.ReadAt(payload, bodyOff); err != nil {
			return oggPage{}, false, err
		}
	}
	return oggPage{granule: granule, serial: serial, payload: payload, nextOff: bodyOff + int64(bodyLen)}, true, nil
}

func oggLastGranule(mr *MeteredReaderAt, serial uint32) uint64 {
	tailLen := min(mr.Size(), int64(64<<10))
	if tailLen < 27 {
		return 0
	}
	buf := make([]byte, tailLen)
	if _, err := mr.ReadAt(buf, mr.Size()-tailLen); err != nil {
		return 0
	}
	le := binary.LittleEndian
	for i := len(buf) - 27; i >= 0; i-- {
		if buf[i] == 'O' && buf[i+1] == 'g' && buf[i+2] == 'g' && buf[i+3] == 'S' {
			if le.Uint32(buf[i+14:i+18]) == serial {
				g := le.Uint64(buf[i+6 : i+14])
				if g != ^uint64(0) && g > 0 {
					return g
				}
			}
		}
	}
	return 0
}

// sampleOgg parses Ogg Opus, Ogg Vorbis, Ogg FLAC, and Ogg Theora (OGV).
func sampleOgg(mr *MeteredReaderAt) (*Result, error) {
	facts := mediaFacts{}
	pos := int64(0)
	mime := "audio/ogg"
	method := "audio_metadata"
	var durationSerial uint32
	var durationRate uint64
	var preSkip uint64
	var gotCodec bool

	// Read up to 8 opening pages to collect BOS ID headers and comment headers (including multiplexed OGV).
	for i := 0; i < 8 && pos < mr.Size(); i++ {
		page, ok, err := readOggPage(mr, pos)
		if err != nil {
			return nil, err
		}
		if !ok {
			break
		}
		pos = page.nextOff
		p := page.payload
		le := binary.LittleEndian

		switch {
		case len(p) >= 19 && string(p[:8]) == "OpusHead":
			gotCodec = true
			if facts["format"] == nil {
				facts["format"] = "Opus"
				mime = "audio/opus"
			}
			ch := uint32(p[9])
			preSkip = uint64(le.Uint16(p[10:12]))
			inputRate := le.Uint32(p[12:16])
			if inputRate == 0 {
				inputRate = 48000
			}
			facts.setAudioParams("opus", ch, inputRate, 0, 0)
			if durationSerial == 0 {
				durationSerial, durationRate = page.serial, 48000 // Opus granule is always 48 kHz
			}
		case len(p) >= 16 && string(p[:8]) == "OpusTags":
			parseVorbisComments(p[8:], facts)
		case len(p) >= 30 && string(p[:7]) == "\x01vorbis":
			gotCodec = true
			if facts["format"] == nil {
				facts["format"] = "Ogg Vorbis"
			}
			ch := uint32(p[11])
			sr := le.Uint32(p[12:16])
			nomBR := le.Uint32(p[20:24]) / 1000
			facts.setAudioParams("vorbis", ch, sr, 0, nomBR)
			if durationSerial == 0 && sr > 0 {
				durationSerial, durationRate = page.serial, uint64(sr)
			}
		case len(p) >= 15 && string(p[:7]) == "\x03vorbis":
			parseVorbisComments(p[7:], facts)
		case len(p) >= 51 && string(p[:5]) == "\x7fFLAC" && string(p[9:13]) == "fLaC":
			gotCodec = true
			if facts["format"] == nil {
				facts["format"] = "Ogg FLAC"
			}
			si := p[17:51]
			v := binary.BigEndian.Uint64(si[10:18])
			sr := uint32(v >> 44)
			ch := uint32((v>>41)&0x7) + 1
			bps := uint32((v>>36)&0x1f) + 1
			totalSamples := v & 0xfffffffff
			facts.setAudioParams("flac", ch, sr, bps, 0)
			if sr > 0 && totalSamples > 0 {
				facts["duration_ms"] = totalSamples * 1000 / uint64(sr)
			} else if durationSerial == 0 && sr > 0 {
				durationSerial, durationRate = page.serial, uint64(sr)
			}
		case len(p) >= 42 && string(p[:7]) == "\x80theora":
			gotCodec = true
			facts["format"] = "Ogg Theora"
			mime = "video/ogg"
			method = "ogg_metadata"
			picW := uint32(p[14])<<16 | uint32(p[15])<<8 | uint32(p[16])
			picH := uint32(p[17])<<16 | uint32(p[18])<<8 | uint32(p[19])
			facts.addTrack(mediaTrack{kind: "video", codec: "theora", width: picW, height: picH})
		case len(p) >= 15 && string(p[:7]) == "\x81theora":
			parseVorbisComments(p[7:], facts)
		case len(p) > 4 && p[0]&0x7f == 4 && facts["format"] == "Ogg FLAC":
			parseVorbisComments(p[4:], facts)
		}
	}
	if !gotCodec {
		return nil, ErrUnsupportedFile
	}
	if facts["duration_ms"] == nil && durationSerial != 0 && durationRate > 0 {
		if last := oggLastGranule(mr, durationSerial); last > preSkip {
			facts["duration_ms"] = (last - preSkip) * 1000 / durationRate
		}
	}
	if dur, ok := facts["duration_ms"].(uint64); ok && dur > 0 && facts["bitrate_kbps"] == nil && facts["video_tracks"] == nil {
		if kbps := uint32(uint64(mr.Size()) * 8 / dur); kbps > 0 {
			facts["bitrate_kbps"] = kbps
		}
	}
	res := headerFacts(method, mime, facts)
	if method == "ogg_metadata" {
		res.Ranges[0].Kind = "movie header"
	} else {
		res.Ranges[0].Kind = "audio header"
	}
	return res, nil
}

// Keep utf8 imported for potential extensions in sibling audio helpers.
var _ = utf8.Valid
