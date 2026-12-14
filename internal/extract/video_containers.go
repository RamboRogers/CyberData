// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
)

func mpegTSPacketLayout(sniff []byte) (stride, syncOff int) {
	if len(sniff) < 192 || looksLikeText(sniff) {
		return 0, 0
	}
	if sniff[0] == 0x47 && len(sniff) >= 377 && sniff[188] == 0x47 && sniff[376] == 0x47 {
		return 188, 0
	}
	if len(sniff) >= 389 && sniff[4] == 0x47 && sniff[196] == 0x47 && sniff[388] == 0x47 {
		return 192, 4
	}
	return 0, 0
}

func mpegTSStreamInfo(streamType byte) (kind, codec string) {
	switch streamType {
	case 0x01:
		return "video", "mpeg1video"
	case 0x02:
		return "video", "mpeg2video"
	case 0x10:
		return "video", "mpeg4"
	case 0x1b:
		return "video", "h264"
	case 0x24:
		return "video", "hevc"
	case 0xea:
		return "video", "vc1"
	case 0x03:
		return "audio", "mp2"
	case 0x04:
		return "audio", "mp3"
	case 0x0f, 0x11:
		return "audio", "aac"
	case 0x81:
		return "audio", "ac3"
	case 0x82, 0x85, 0x86:
		return "audio", "dts"
	case 0x83:
		return "audio", "truehd"
	case 0x84, 0x87:
		return "audio", "eac3"
	case 0x80:
		return "audio", "pcm"
	case 0x90:
		return "subtitle", "pgs"
	}
	return "", ""
}

func parseTSPCR(pkt []byte) (uint64, bool) {
	if len(pkt) < 12 || pkt[0] != 0x47 {
		return 0, false
	}
	afc := (pkt[3] >> 4) & 3
	if afc != 2 && afc != 3 {
		return 0, false
	}
	afLen := int(pkt[4])
	if afLen < 7 || 5+afLen > len(pkt) || pkt[5]&0x10 == 0 {
		return 0, false
	}
	// 33-bit 90 kHz PCR base
	base := uint64(pkt[6])<<25 | uint64(pkt[7])<<17 | uint64(pkt[8])<<9 | uint64(pkt[9])<<1 | uint64(pkt[10]>>7)
	return base, true
}

func parseTSPESPTS(pkt []byte) (uint64, bool) {
	if len(pkt) < 18 || pkt[0] != 0x47 || pkt[1]&0x40 == 0 {
		return 0, false
	}
	afc := (pkt[3] >> 4) & 3
	off := 4
	if afc == 2 {
		return 0, false
	}
	if afc == 3 {
		off += 1 + int(pkt[4])
	}
	if off+14 > len(pkt) || pkt[off] != 0 || pkt[off+1] != 0 || pkt[off+2] != 1 {
		return 0, false
	}
	if pkt[off+7]&0x80 == 0 {
		return 0, false
	}
	p := pkt[off+9:]
	pts := (uint64(p[0]&0x0e) << 29) | (uint64(p[1]) << 22) | (uint64(p[2]&0xfe) << 14) | (uint64(p[3]) << 7) | (uint64(p[4]) >> 1)
	return pts, true
}

// sampleMPEGTS reads PAT/PMT elementary streams, languages, and head/tail PCR/PTS duration from .ts/.m2ts/.mts.
func sampleMPEGTS(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	stride, syncOff := mpegTSPacketLayout(sniff)
	if stride == 0 {
		return nil, ErrUnsupportedFile
	}
	headLen := min(mr.Size(), int64(256<<10))
	head := make([]byte, headLen)
	if _, err := mr.ReadAt(head, 0); err != nil {
		return nil, err
	}

	facts := mediaFacts{"format": "MPEG-TS"}
	if stride == 192 {
		facts["format"] = "M2TS"
	}

	var pmtPID uint16
	var gotPMT bool
	var firstClock uint64
	var hasFirstClock bool

	for pos := 0; pos+stride <= len(head); pos += stride {
		pkt := head[pos+syncOff : pos+syncOff+188]
		if pkt[0] != 0x47 {
			continue
		}
		if !hasFirstClock {
			if pcr, ok := parseTSPCR(pkt); ok {
				firstClock, hasFirstClock = pcr, true
			} else if pts, ok := parseTSPESPTS(pkt); ok {
				firstClock, hasFirstClock = pts, true
			}
		}
		pid := binary.BigEndian.Uint16(pkt[1:3]) & 0x1fff
		pusi := pkt[1]&0x40 != 0
		afc := (pkt[3] >> 4) & 3
		if !pusi || (afc != 1 && afc != 3) {
			continue
		}
		off := 4
		if afc == 3 {
			off += 1 + int(pkt[4])
		}
		if off >= 188 {
			continue
		}
		ptr := int(pkt[off])
		off += 1 + ptr
		if off+8 > 188 {
			continue
		}
		sec := pkt[off:]
		secLen := int(binary.BigEndian.Uint16(sec[1:3]) & 0x0fff)
		if secLen < 5 || 3+secLen > len(sec) {
			continue
		}
		// PAT (PID 0, table_id 0x00)
		if pid == 0 && sec[0] == 0x00 && pmtPID == 0 {
			end := 3 + secLen - 4
			for i := 8; i+4 <= end; i += 4 {
				prog := binary.BigEndian.Uint16(sec[i : i+2])
				p := binary.BigEndian.Uint16(sec[i+2:i+4]) & 0x1fff
				if prog != 0 && p != 0 {
					pmtPID = p
					break
				}
			}
		}
		// PMT (table_id 0x02)
		if pmtPID != 0 && pid == pmtPID && sec[0] == 0x02 && !gotPMT {
			gotPMT = true
			progInfoLen := int(binary.BigEndian.Uint16(sec[10:12]) & 0x0fff)
			end := 3 + secLen - 4
			i := 12 + progInfoLen
			for i+5 <= end {
				st := sec[i]
				esInfoLen := int(binary.BigEndian.Uint16(sec[i+3:i+5]) & 0x0fff)
				descStart := i + 5
				descEnd := descStart + esInfoLen
				if descEnd > end {
					break
				}
				kind, codec := mpegTSStreamInfo(st)
				var lang string
				// Parse ES descriptors for language (0x0A) or AC-3/DTS/DVB subtitles on private stream 0x06
				for d := descStart; d+2 <= descEnd; {
					dTag := sec[d]
					dLen := int(sec[d+1])
					d += 2
					if d+dLen > descEnd {
						break
					}
					switch dTag {
					case 0x0a: // ISO_639_language_descriptor
						if dLen >= 3 {
							lang = mediaString(sec[d : d+3])
						}
					case 0x6a: // AC-3 descriptor
						if kind == "" {
							kind, codec = "audio", "ac3"
						}
					case 0x7a: // Enhanced AC-3
						if kind == "" {
							kind, codec = "audio", "eac3"
						}
					case 0x7b: // DTS
						if kind == "" {
							kind, codec = "audio", "dts"
						}
					case 0x59: // DVB subtitle
						if kind == "" {
							kind, codec = "subtitle", "dvb_subtitle"
						}
					}
					d += dLen
				}
				if kind != "" {
					facts.addTrack(mediaTrack{kind: kind, codec: codec, language: lang})
				}
				i = descEnd
			}
		}
	}

	if !gotPMT && !hasFirstClock {
		return nil, ErrUnsupportedFile
	}

	// Read bounded tail for last PCR/PTS to estimate duration
	if hasFirstClock && mr.Size() > int64(stride*2) {
		tailLen := min(mr.Size(), int64(256<<10))
		tailOff := ((mr.Size() - tailLen) / int64(stride)) * int64(stride)
		tail := make([]byte, mr.Size()-tailOff)
		if _, err := mr.ReadAt(tail, tailOff); err == nil {
			for pos := (len(tail)/stride)*stride - stride; pos >= 0; pos -= stride {
				pkt := tail[pos+syncOff : pos+syncOff+188]
				if pkt[0] != 0x47 {
					continue
				}
				var lastClock uint64
				var ok bool
				if lastClock, ok = parseTSPCR(pkt); !ok {
					lastClock, ok = parseTSPESPTS(pkt)
				}
				if ok && lastClock > firstClock {
					facts["duration_ms"] = (lastClock - firstClock) / 90
					break
				}
			}
		}
	}

	mime := "video/mp2t"
	if facts["video_tracks"] == nil && facts["audio_tracks"] != nil {
		mime = "audio/mp2t"
	}
	res := headerFacts("mpegts_metadata", mime, facts)
	res.Ranges[0].Kind = "movie header"
	return res, nil
}

func parseMPEGPackSCR(b []byte) (uint64, bool) {
	if len(b) < 10 || b[0] != 0 || b[1] != 0 || b[2] != 1 || b[3] != 0xba {
		return 0, false
	}
	if b[4]&0xc0 == 0x40 { // MPEG-2
		scr := (uint64(b[4]&0x38) << 27) | (uint64(b[4]&0x03) << 28) |
			(uint64(b[5]) << 20) | (uint64(b[6]&0xf8) << 12) |
			(uint64(b[6]&0x03) << 13) | (uint64(b[7]) << 5) | (uint64(b[8]) >> 3)
		return scr, true
	}
	if b[4]&0xf0 == 0x20 { // MPEG-1
		scr := (uint64(b[4]&0x0e) << 29) | (uint64(b[5]) << 22) |
			(uint64(b[6]&0xfe) << 14) | (uint64(b[7]) << 7) | (uint64(b[8]) >> 1)
		return scr, true
	}
	return 0, false
}

// sampleMPEGPS parses MPEG Program Stream (.mpg, .mpeg, .vob) headers.
func sampleMPEGPS(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	if len(sniff) < 12 || !bytes.HasPrefix(sniff, []byte{0x00, 0x00, 0x01, 0xba}) {
		return nil, ErrUnsupportedFile
	}
	headLen := min(mr.Size(), int64(128<<10))
	head := make([]byte, headLen)
	if _, err := mr.ReadAt(head, 0); err != nil {
		return nil, err
	}
	facts := mediaFacts{"format": "MPEG"}
	firstSCR, hasFirst := parseMPEGPackSCR(head)

	var seenVideo, seenAudio bool
	var width, height uint32
	for i := 0; i+8 <= len(head); i++ {
		if head[i] != 0 || head[i+1] != 0 || head[i+2] != 1 {
			continue
		}
		code := head[i+3]
		switch {
		case code == 0xb3 && width == 0 && i+7 <= len(head): // MPEG-1/2 sequence header
			w := uint32(head[i+4])<<4 | uint32(head[i+5]>>4)
			h := uint32(head[i+5]&0x0f)<<8 | uint32(head[i+6])
			if w >= 16 && w <= 4096 && h >= 16 && h <= 4096 {
				width, height = w, h
			}
		case code >= 0xe0 && code <= 0xef && !seenVideo:
			seenVideo = true
		case code >= 0xc0 && code <= 0xdf && !seenAudio:
			seenAudio = true
			facts.addTrack(mediaTrack{kind: "audio", codec: "mp2"})
		case code == 0xbd && !seenAudio: // DVD private stream 1 (typically AC-3/DTS/LPCM)
			seenAudio = true
			facts.addTrack(mediaTrack{kind: "audio", codec: "ac3"})
		}
	}
	if seenVideo || width > 0 {
		facts.addTrack(mediaTrack{kind: "video", codec: "mpeg2video", width: width, height: height})
	}
	if !seenVideo && !seenAudio && !hasFirst {
		return nil, ErrUnsupportedFile
	}
	if hasFirst && mr.Size() > 16 {
		tailLen := min(mr.Size(), int64(64<<10))
		tail := make([]byte, tailLen)
		if _, err := mr.ReadAt(tail, mr.Size()-tailLen); err == nil {
			for i := len(tail) - 10; i >= 0; i-- {
				if scr, ok := parseMPEGPackSCR(tail[i:]); ok && scr > firstSCR {
					facts["duration_ms"] = (scr - firstSCR) / 90
					break
				}
			}
		}
	}
	res := headerFacts("mpegps_metadata", "video/mpeg", facts)
	res.Ranges[0].Kind = "movie header"
	return res, nil
}

func flvVideoCodec(id int) string {
	switch id {
	case 2:
		return "flv1"
	case 3:
		return "flashsv"
	case 4:
		return "vp6f"
	case 5:
		return "vp6a"
	case 7:
		return "h264"
	case 12:
		return "hevc"
	}
	return ""
}

func flvAudioCodec(id int) string {
	switch id {
	case 0, 3:
		return "pcm"
	case 1:
		return "adpcm"
	case 2:
		return "mp3"
	case 4, 5, 6:
		return "nellymoser"
	case 10:
		return "aac"
	case 11:
		return "speex"
	}
	return ""
}

// sampleFLV parses Flash Video (.flv) headers and AMF0 onMetadata script tags.
func sampleFLV(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	if len(sniff) < 13 || string(sniff[:3]) != "FLV" || sniff[3] != 1 {
		return nil, ErrUnsupportedFile
	}
	be := binary.BigEndian
	flags := sniff[4]
	dataOff := int64(be.Uint32(sniff[5:9]))
	if dataOff < 9 || dataOff > mr.Size() {
		return nil, ErrUnsupportedFile
	}
	facts := mediaFacts{"format": "FLV"}
	pos := dataOff + 4 // skip PreviousTagSize0
	var width, height uint32
	var vCodec, aCodec string
	var aRate, aCh uint32

	for tags := 0; tags < 16 && pos+11 <= mr.Size(); tags++ {
		var th [11]byte
		if _, err := mr.ReadAt(th[:], pos); err != nil {
			return nil, err
		}
		tagType := th[0] & 0x1f
		dataSize := int64(th[1])<<16 | int64(th[2])<<8 | int64(th[3])
		pos += 11
		if dataSize < 0 || dataSize > mr.Size()-pos {
			break
		}
		switch tagType {
		case 18: // Script data (AMF0 onMetadata)
			if dataSize > 0 && dataSize <= 64<<10 {
				buf := make([]byte, dataSize)
				if _, err := mr.ReadAt(buf, pos); err == nil {
					parseFLVMetadata(buf, facts, &width, &height, &vCodec, &aCodec, &aRate, &aCh)
				}
			}
		case 9: // Video tag
			if vCodec == "" && dataSize >= 1 {
				var b [1]byte
				if _, err := mr.ReadAt(b[:], pos); err == nil {
					vCodec = flvVideoCodec(int(b[0] & 0x0f))
				}
			}
		case 8: // Audio tag
			if aCodec == "" && dataSize >= 1 {
				var b [1]byte
				if _, err := mr.ReadAt(b[:], pos); err == nil {
					aCodec = flvAudioCodec(int(b[0] >> 4))
					rates := [4]uint32{5512, 11025, 22050, 44100}
					if aRate == 0 {
						aRate = rates[(b[0]>>2)&3]
					}
					if aCh == 0 {
						aCh = uint32(1 + (b[0] & 1))
					}
				}
			}
		}
		pos += dataSize + 4
		if vCodec != "" && aCodec != "" && facts["duration_ms"] != nil {
			break
		}
	}
	if flags&1 != 0 || vCodec != "" || width > 0 {
		facts.addTrack(mediaTrack{kind: "video", codec: vCodec, width: width, height: height})
	}
	if flags&4 != 0 || aCodec != "" {
		facts.addTrack(mediaTrack{kind: "audio", codec: aCodec, channels: aCh, rate: aRate})
	}
	mime := "video/x-flv"
	if facts["video_tracks"] == nil && facts["audio_tracks"] != nil {
		mime = "audio/x-flv"
	}
	res := headerFacts("flv_metadata", mime, facts)
	res.Ranges[0].Kind = "movie header"
	return res, nil
}

func parseFLVMetadata(buf []byte, facts mediaFacts, width, height *uint32, vCodec, aCodec *string, aRate, aCh *uint32) {
	be := binary.BigEndian
	readStr := func(pos int) (string, int, bool) {
		if pos+2 > len(buf) {
			return "", pos, false
		}
		n := int(be.Uint16(buf[pos : pos+2]))
		pos += 2
		if pos+n > len(buf) {
			return "", pos, false
		}
		return string(buf[pos : pos+n]), pos + n, true
	}
	if len(buf) < 15 || buf[0] != 2 { // AMF0 string
		return
	}
	name, pos, ok := readStr(1)
	if !ok || name != "onMetaData" || pos >= len(buf) {
		return
	}
	typ := buf[pos]
	pos++
	if typ == 8 { // ECMA array has 4-byte count prefix
		if pos+4 > len(buf) {
			return
		}
		pos += 4
	} else if typ != 3 { // Object
		return
	}
	for range 64 {
		key, next, ok := readStr(pos)
		if !ok {
			return
		}
		pos = next
		if key == "" && pos < len(buf) && buf[pos] == 9 { // object end marker
			return
		}
		if pos >= len(buf) {
			return
		}
		vType := buf[pos]
		pos++
		k := strings.ToLower(key)
		switch vType {
		case 0: // Number (float64)
			if pos+8 > len(buf) {
				return
			}
			v := math.Float64frombits(be.Uint64(buf[pos : pos+8]))
			pos += 8
			if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
				continue
			}
			switch k {
			case "duration":
				facts["duration_ms"] = uint64(math.Round(v * 1000))
			case "width":
				*width = uint32(math.Round(v))
			case "height":
				*height = uint32(math.Round(v))
			case "videocodecid":
				if c := flvVideoCodec(int(v)); c != "" {
					*vCodec = c
				}
			case "audiocodecid":
				if c := flvAudioCodec(int(v)); c != "" {
					*aCodec = c
				}
			case "audiosamplerate":
				*aRate = uint32(math.Round(v))
			}
		case 1: // Boolean
			if pos+1 > len(buf) {
				return
			}
			b := buf[pos] != 0
			pos++
			if k == "stereo" {
				if b {
					*aCh = 2
				} else {
					*aCh = 1
				}
			}
		case 2: // String
			s, n2, ok := readStr(pos)
			if !ok {
				return
			}
			pos = n2
			if tag := mediaTag(k); tag != "" {
				facts.setTag(tag, mediaString([]byte(s)))
			}
		case 5, 6: // Null, Undefined
		default:
			return // stop cleanly on complex nested AMF values
		}
	}
}
