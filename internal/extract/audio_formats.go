// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
)

func wavFormatCodec(tag uint16) string {
	switch tag {
	case 0x0001:
		return "pcm"
	case 0x0003:
		return "pcm_float"
	case 0x0006:
		return "alaw"
	case 0x0007:
		return "mulaw"
	case 0x0050:
		return "mp2"
	case 0x0055:
		return "mp3"
	case 0x0160, 0x0161:
		return "wma"
	case 0x0162:
		return "wmapro"
	case 0x0163:
		return "wmalossless"
	case 0x2000:
		return "ac3"
	case 0x2001:
		return "dts"
	case 0x00ff, 0x1600, 0x1601, 0x1610:
		return "aac"
	case 0xf1ac:
		return "flac"
	case 0xfffe:
		return "pcm"
	}
	return ""
}

func parseRIFFInfo(mr *MeteredReaderAt, pos, end int64, facts mediaFacts) error {
	le := binary.LittleEndian
	for chunks := 0; pos+8 <= end && chunks < 64; chunks++ {
		var hdr [8]byte
		if _, err := mr.ReadAt(hdr[:], pos); err != nil {
			return err
		}
		id := string(hdr[:4])
		size := int64(le.Uint32(hdr[4:8]))
		pos += 8
		if size > end-pos {
			break
		}
		var key string
		switch id {
		case "INAM":
			key = "title"
		case "IART":
			key = "artist"
		case "IPRD":
			key = "album"
		case "IGNR":
			key = "genre"
		case "ICRD":
			key = "date"
		case "ITRK", "IPRT":
			key = "track_number"
		}
		if key != "" && size > 0 && size <= 512 {
			buf := make([]byte, size)
			if _, err := mr.ReadAt(buf, pos); err != nil {
				return err
			}
			val := mediaString(buf)
			if val == "" {
				val = decodeLatin1(buf)
			}
			facts.setTag(key, val)
		}
		pos += size
		if size%2 == 1 && pos < end {
			pos++
		}
	}
	return nil
}

// sampleRIFF parses WAV (RIFF/RF64 WAVE) and AVI (RIFF AVI ) containers without reading media payloads.
func sampleRIFF(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	if len(sniff) < 12 {
		return nil, ErrUnsupportedFile
	}
	sig := string(sniff[:4])
	form := string(sniff[8:12])
	if (sig != "RIFF" && sig != "RF64") || (form != "WAVE" && form != "AVI ") {
		return nil, ErrUnsupportedFile
	}
	if form == "AVI " {
		return sampleAVI(mr)
	}
	return sampleWAV(mr, sig == "RF64")
}

func sampleWAV(mr *MeteredReaderAt, rf64 bool) (*Result, error) {
	facts := mediaFacts{"format": "WAV"}
	le := binary.LittleEndian
	pos := int64(12)
	end := mr.Size()
	var byteRate uint32
	var dataSize uint64
	var gotFmt bool

	for chunks := 0; pos+8 <= end && chunks < 128; chunks++ {
		var hdr [8]byte
		if _, err := mr.ReadAt(hdr[:], pos); err != nil {
			return nil, err
		}
		id := string(hdr[:4])
		size := uint64(le.Uint32(hdr[4:8]))
		pos += 8
		if rf64 && id == "ds64" && size >= 24 && int64(size) <= end-pos {
			var ds [24]byte
			if _, err := mr.ReadAt(ds[:], pos); err != nil {
				return nil, err
			}
			dataSize = le.Uint64(ds[8:16])
		} else if id == "fmt " && size >= 16 && int64(size) <= end-pos {
			var fmtBuf [40]byte
			n := min(int64(size), int64(len(fmtBuf)))
			if _, err := mr.ReadAt(fmtBuf[:n], pos); err != nil {
				return nil, err
			}
			tag := le.Uint16(fmtBuf[0:2])
			ch := uint32(le.Uint16(fmtBuf[2:4]))
			sr := le.Uint32(fmtBuf[4:8])
			byteRate = le.Uint32(fmtBuf[8:12])
			bps := uint32(le.Uint16(fmtBuf[14:16]))
			codec := wavFormatCodec(tag)
			if tag == 0xfffe && n >= 26 { // WAVE_FORMAT_EXTENSIBLE subformat
				if sub := wavFormatCodec(le.Uint16(fmtBuf[24:26])); sub != "" {
					codec = sub
				}
			}
			if codec == "" {
				codec = "pcm"
			}
			if ch > 0 && sr > 0 {
				gotFmt = true
				facts.setAudioParams(codec, ch, sr, bps, byteRate*8/1000)
			}
		} else if id == "data" {
			if dataSize == 0 {
				dataSize = size
			}
		} else if id == "LIST" && size >= 4 && int64(size) <= end-pos {
			var listType [4]byte
			if _, err := mr.ReadAt(listType[:], pos); err != nil {
				return nil, err
			}
			if string(listType[:]) == "INFO" {
				if err := parseRIFFInfo(mr, pos+4, pos+int64(size), facts); err != nil {
					return nil, err
				}
			}
		} else if (id == "id3 " || id == "ID3 ") && size >= 10 && int64(size) <= end-pos {
			if _, err := parseID3v2At(mr, pos, pos+int64(size), facts); err != nil {
				return nil, err
			}
		}
		if id == "data" && rf64 && dataSize > uint64(end-pos) {
			break
		}
		step := int64(size)
		if id == "data" && rf64 && size == 0xffffffff && dataSize > 0 {
			step = int64(dataSize)
		}
		if step < 0 || step > end-pos {
			break
		}
		pos += step
		if step%2 == 1 && pos < end {
			pos++
		}
	}
	if !gotFmt {
		return nil, ErrUnsupportedFile
	}
	if byteRate > 0 && dataSize > 0 && dataSize < math.MaxUint64/1000 {
		facts["duration_ms"] = dataSize * 1000 / uint64(byteRate)
	}
	res := headerFacts("audio_metadata", "audio/wav", facts)
	res.Ranges[0].Kind = "audio header"
	return res, nil
}

func sampleAVI(mr *MeteredReaderAt) (*Result, error) {
	facts := mediaFacts{"format": "AVI"}
	le := binary.LittleEndian
	pos := int64(12)
	end := mr.Size()
	var gotHeader bool

	for chunks := 0; pos+8 <= end && chunks < 128; chunks++ {
		var hdr [8]byte
		if _, err := mr.ReadAt(hdr[:], pos); err != nil {
			return nil, err
		}
		id := string(hdr[:4])
		size := int64(le.Uint32(hdr[4:8]))
		pos += 8
		if size < 0 || size > end-pos {
			break
		}
		if id == "LIST" && size >= 4 {
			var listType [4]byte
			if _, err := mr.ReadAt(listType[:], pos); err != nil {
				return nil, err
			}
			switch string(listType[:]) {
			case "hdrl":
				if err := parseAVIHdrl(mr, pos+4, pos+size, facts, &gotHeader); err != nil {
					return nil, err
				}
			case "INFO":
				if err := parseRIFFInfo(mr, pos+4, pos+size, facts); err != nil {
					return nil, err
				}
			}
			// Explicitly skip "movi" list by jumping pos += size!
		}
		pos += size
		if size%2 == 1 && pos < end {
			pos++
		}
	}
	if !gotHeader && facts["video_tracks"] == nil && facts["audio_tracks"] == nil {
		return nil, ErrUnsupportedFile
	}
	mime := "video/x-msvideo"
	if facts["video_tracks"] == nil && facts["audio_tracks"] != nil {
		mime = "audio/x-msvideo"
	}
	res := headerFacts("avi_metadata", mime, facts)
	res.Ranges[0].Kind = "movie header"
	return res, nil
}

func parseAVIHdrl(mr *MeteredReaderAt, pos, end int64, facts mediaFacts, gotHeader *bool) error {
	le := binary.LittleEndian
	for chunks := 0; pos+8 <= end && chunks < 64; chunks++ {
		var hdr [8]byte
		if _, err := mr.ReadAt(hdr[:], pos); err != nil {
			return err
		}
		id := string(hdr[:4])
		size := int64(le.Uint32(hdr[4:8]))
		pos += 8
		if size < 0 || size > end-pos {
			break
		}
		if id == "avih" && size >= 40 {
			var avih [40]byte
			if _, err := mr.ReadAt(avih[:], pos); err != nil {
				return err
			}
			usPerFrame := uint64(le.Uint32(avih[0:4]))
			totalFrames := uint64(le.Uint32(avih[16:20]))
			w := le.Uint32(avih[32:36])
			h := le.Uint32(avih[36:40])
			*gotHeader = true
			if w > 0 && h > 0 {
				facts["width"], facts["height"] = w, h
			}
			if usPerFrame > 0 && totalFrames > 0 && totalFrames < math.MaxUint64/usPerFrame {
				facts["duration_ms"] = usPerFrame * totalFrames / 1000
			}
		} else if id == "LIST" && size >= 4 {
			var lt [4]byte
			if _, err := mr.ReadAt(lt[:], pos); err != nil {
				return err
			}
			if string(lt[:]) == "strl" {
				if err := parseAVIStrl(mr, pos+4, pos+size, facts); err != nil {
					return err
				}
			}
		}
		pos += size
		if size%2 == 1 && pos < end {
			pos++
		}
	}
	return nil
}

func parseAVIStrl(mr *MeteredReaderAt, pos, end int64, facts mediaFacts) error {
	le := binary.LittleEndian
	var tr mediaTrack
	for chunks := 0; pos+8 <= end && chunks < 32; chunks++ {
		var hdr [8]byte
		if _, err := mr.ReadAt(hdr[:], pos); err != nil {
			return err
		}
		id := string(hdr[:4])
		size := int64(le.Uint32(hdr[4:8]))
		pos += 8
		if size < 0 || size > end-pos {
			break
		}
		if id == "strh" && size >= 56 {
			var strh [56]byte
			if _, err := mr.ReadAt(strh[:], pos); err != nil {
				return err
			}
			switch string(strh[0:4]) {
			case "vids":
				tr.kind = "video"
				if c := fourCC(strh[4:8]); c != "" {
					tr.codec = c
				}
			case "auds":
				tr.kind = "audio"
			case "txts":
				tr.kind = "subtitle"
			}
			// Fallback duration from video stream header if avih lacked totalFrames
			if tr.kind == "video" && facts["duration_ms"] == nil {
				scale := uint64(le.Uint32(strh[20:24]))
				rate := uint64(le.Uint32(strh[24:28]))
				length := uint64(le.Uint32(strh[32:36]))
				if rate > 0 && scale > 0 && length > 0 && length < math.MaxUint64/1000/scale {
					facts["duration_ms"] = length * scale * 1000 / rate
				}
			}
		} else if id == "strf" && size >= 16 {
			switch tr.kind {
			case "video":
				if size >= 20 {
					var bih [20]byte
					if _, err := mr.ReadAt(bih[:], pos); err != nil {
						return err
					}
					w := le.Uint32(bih[4:8])
					h := le.Uint32(bih[8:12])
					if w > 0 && h > 0 {
						tr.width, tr.height = w, h
					}
					if c := fourCC(bih[16:20]); c != "" {
						tr.codec = c
					}
				}
			case "audio":
				var wf [16]byte
				if _, err := mr.ReadAt(wf[:], pos); err != nil {
					return err
				}
				if c := wavFormatCodec(le.Uint16(wf[0:2])); c != "" {
					tr.codec = c
				}
				tr.channels = uint32(le.Uint16(wf[2:4]))
				tr.rate = le.Uint32(wf[4:8])
			}
		}
		pos += size
		if size%2 == 1 && pos < end {
			pos++
		}
	}
	if tr.kind != "" {
		facts.addTrack(tr)
	}
	return nil
}

// decodeIEEE80 decodes an 80-bit IEEE 754 extended float (AIFF sample rate).
func decodeIEEE80(b []byte) uint32 {
	if len(b) < 10 {
		return 0
	}
	exp := int(binary.BigEndian.Uint16(b[:2]) & 0x7fff)
	mant := binary.BigEndian.Uint64(b[2:10])
	if exp == 0 && mant == 0 {
		return 0
	}
	val := math.Ldexp(float64(mant), exp-16383-63)
	if val <= 0 || val > math.MaxUint32 {
		return 0
	}
	return uint32(math.Round(val))
}

func sampleAIFF(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	if len(sniff) < 12 || string(sniff[:4]) != "FORM" {
		return nil, ErrUnsupportedFile
	}
	form := string(sniff[8:12])
	if form != "AIFF" && form != "AIFC" {
		return nil, ErrUnsupportedFile
	}
	facts := mediaFacts{"format": form}
	be := binary.BigEndian
	pos := int64(12)
	end := mr.Size()
	var gotComm bool

	for chunks := 0; pos+8 <= end && chunks < 128; chunks++ {
		var hdr [8]byte
		if _, err := mr.ReadAt(hdr[:], pos); err != nil {
			return nil, err
		}
		id := string(hdr[:4])
		size := int64(be.Uint32(hdr[4:8]))
		pos += 8
		if size < 0 || size > end-pos {
			break
		}
		switch id {
		case "COMM":
			if size >= 18 {
				var comm [22]byte
				n := min(size, int64(len(comm)))
				if _, err := mr.ReadAt(comm[:n], pos); err != nil {
					return nil, err
				}
				ch := uint32(be.Uint16(comm[0:2]))
				frames := uint64(be.Uint32(comm[2:6]))
				bps := uint32(be.Uint16(comm[6:8]))
				sr := decodeIEEE80(comm[8:18])
				codec := "pcm"
				if form == "AIFC" && n >= 22 {
					if c := strings.ToLower(fourCC(comm[18:22])); c != "" && c != "none" {
						codec = c
					}
				}
				if ch > 0 && sr > 0 {
					gotComm = true
					if frames > 0 && frames < math.MaxUint64/1000 {
						facts["duration_ms"] = frames * 1000 / uint64(sr)
					}
					var kbps uint32
					if bps > 0 && codec == "pcm" {
						kbps = ch * sr * bps / 1000
					}
					facts.setAudioParams(codec, ch, sr, bps, kbps)
				}
			}
		case "NAME":
			if size > 0 && size <= 512 {
				buf := make([]byte, size)
				if _, err := mr.ReadAt(buf, pos); err == nil {
					facts.setTag("title", decodeLatin1(buf))
				}
			}
		case "AUTH":
			if size > 0 && size <= 512 {
				buf := make([]byte, size)
				if _, err := mr.ReadAt(buf, pos); err == nil {
					facts.setTag("artist", decodeLatin1(buf))
				}
			}
		case "ID3 ", "id3 ":
			if size >= 10 {
				if _, err := parseID3v2At(mr, pos, pos+size, facts); err != nil {
					return nil, err
				}
			}
		}
		pos += size
		if size%2 == 1 && pos < end {
			pos++
		}
	}
	if !gotComm {
		return nil, ErrUnsupportedFile
	}
	res := headerFacts("audio_metadata", "audio/aiff", facts)
	res.Ranges[0].Kind = "audio header"
	return res, nil
}

// ASF GUIDs (16 bytes, little-endian mixed representation as stored on disk)
var (
	asfHeaderGUID         = []byte{0x30, 0x26, 0xb2, 0x75, 0x8e, 0x66, 0xcf, 0x11, 0xa6, 0xd9, 0x00, 0xaa, 0x00, 0x62, 0xce, 0x6c}
	asfFilePropsGUID      = []byte{0xa1, 0xdc, 0xab, 0x8c, 0x47, 0xa9, 0xcf, 0x11, 0x8e, 0xe4, 0x00, 0xc0, 0x0c, 0x20, 0x53, 0x65}
	asfStreamPropsGUID    = []byte{0x91, 0x07, 0xdc, 0xb7, 0xb7, 0xa9, 0xcf, 0x11, 0x8e, 0xe6, 0x00, 0xc0, 0x0c, 0x20, 0x53, 0x65}
	asfContentDescGUID    = []byte{0x33, 0x26, 0xb2, 0x75, 0x8e, 0x66, 0xcf, 0x11, 0xa6, 0xd9, 0x00, 0xaa, 0x00, 0x62, 0xce, 0x6c}
	asfExtContentDescGUID = []byte{0x40, 0xa4, 0xd0, 0xd2, 0x07, 0xe3, 0xd2, 0x11, 0x97, 0xf0, 0x00, 0xa0, 0xc9, 0x5e, 0xa8, 0x50}
	asfEncryptGUID        = []byte{0xfb, 0xb3, 0x11, 0x22, 0x23, 0xbd, 0xd2, 0x11, 0xb4, 0xb7, 0x00, 0xa0, 0xc9, 0x55, 0xfc, 0x6e}
	asfExtEncryptGUID     = []byte{0x14, 0xe6, 0x8a, 0x29, 0x22, 0x26, 0x17, 0x4c, 0xb9, 0x35, 0xda, 0xe0, 0x7e, 0xe9, 0x28, 0x9c}
	asfAudioMediaGUID     = []byte{0x40, 0x9e, 0x69, 0xf8, 0x4d, 0x5b, 0xcf, 0x11, 0xa8, 0xfd, 0x00, 0x80, 0x5f, 0x5c, 0x44, 0x2b}
	asfVideoMediaGUID     = []byte{0xc0, 0xef, 0x19, 0xbc, 0x4d, 0x5b, 0xcf, 0x11, 0xa8, 0xfd, 0x00, 0x80, 0x5f, 0x5c, 0x44, 0x2b}
)

// sampleASF parses WMA and WMV (ASF) header objects without touching the Data Object.
func sampleASF(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	if len(sniff) < 30 || !bytes.Equal(sniff[:16], asfHeaderGUID) {
		return nil, ErrUnsupportedFile
	}
	le := binary.LittleEndian
	hdrSize := int64(le.Uint64(sniff[16:24]))
	numObjects := le.Uint32(sniff[24:28])
	if hdrSize < 30 || hdrSize > mr.Size() || hdrSize > 4<<20 {
		return nil, ErrUnsupportedFile
	}
	if numObjects > 256 {
		numObjects = 256
	}
	facts := mediaFacts{}
	pos := int64(30)
	var bitrate uint32

	for i := uint32(0); i < numObjects && pos+24 <= hdrSize; i++ {
		var oh [24]byte
		if _, err := mr.ReadAt(oh[:], pos); err != nil {
			return nil, err
		}
		guid := oh[:16]
		objSize := int64(le.Uint64(oh[16:24]))
		if objSize < 24 || pos+objSize > hdrSize {
			break
		}
		bodyOff := pos + 24
		bodyLen := objSize - 24
		pos += objSize

		switch {
		case bytes.Equal(guid, asfEncryptGUID) || bytes.Equal(guid, asfExtEncryptGUID):
			return nil, ErrEncryptedFile
		case bytes.Equal(guid, asfFilePropsGUID) && bodyLen >= 80:
			var fp [80]byte
			if _, err := mr.ReadAt(fp[:], bodyOff); err != nil {
				return nil, err
			}
			playDur := le.Uint64(fp[40:48]) // 100-ns units
			prerollMs := le.Uint64(fp[56:64])
			durMs := playDur / 10000
			if durMs > prerollMs {
				durMs -= prerollMs
			}
			if durMs > 0 {
				facts["duration_ms"] = durMs
			}
			bitrate = le.Uint32(fp[76:80]) / 1000
		case bytes.Equal(guid, asfStreamPropsGUID) && bodyLen >= 54:
			var sp [54]byte
			if _, err := mr.ReadAt(sp[:], bodyOff); err != nil {
				return nil, err
			}
			tsLen := int64(le.Uint32(sp[40:44]))
			if tsLen > 0 && 54+tsLen <= bodyLen {
				switch {
				case bytes.Equal(sp[:16], asfAudioMediaGUID) && tsLen >= 16:
					var wf [16]byte
					if _, err := mr.ReadAt(wf[:], bodyOff+54); err == nil {
						codec := wavFormatCodec(le.Uint16(wf[0:2]))
						if codec == "" {
							codec = "wma"
						}
						ch := uint32(le.Uint16(wf[2:4]))
						sr := le.Uint32(wf[4:8])
						br := le.Uint32(wf[8:12]) * 8 / 1000
						bps := uint32(le.Uint16(wf[14:16]))
						facts.setAudioParams(codec, ch, sr, bps, br)
					}
				case bytes.Equal(sp[:16], asfVideoMediaGUID) && tsLen >= 31:
					var vh [31]byte
					if _, err := mr.ReadAt(vh[:], bodyOff+54); err == nil {
						w := le.Uint32(vh[0:4])
						h := le.Uint32(vh[4:8])
						codec := fourCC(vh[27:31])
						if codec == "" {
							codec = "wmv"
						}
						facts.addTrack(mediaTrack{kind: "video", codec: codec, width: w, height: h})
					}
				}
			}
		case bytes.Equal(guid, asfContentDescGUID) && bodyLen >= 10 && bodyLen <= 64<<10:
			buf := make([]byte, bodyLen)
			if _, err := mr.ReadAt(buf, bodyOff); err == nil {
				tLen := int(le.Uint16(buf[0:2]))
				aLen := int(le.Uint16(buf[2:4]))
				off := 10
				if off+tLen <= len(buf) {
					facts.setTag("title", decodeUTF16(buf[off:off+tLen], false))
					off += tLen
				}
				if off+aLen <= len(buf) {
					facts.setTag("artist", decodeUTF16(buf[off:off+aLen], false))
				}
			}
		case bytes.Equal(guid, asfExtContentDescGUID) && bodyLen >= 2 && bodyLen <= 256<<10:
			buf := make([]byte, bodyLen)
			if _, err := mr.ReadAt(buf, bodyOff); err == nil {
				parseASFExtDescriptors(buf, facts)
			}
		}
	}
	if facts["video_tracks"] == nil && facts["audio_tracks"] == nil {
		return nil, ErrUnsupportedFile
	}
	if facts["video_tracks"] != nil {
		facts["format"] = "WMV"
		res := headerFacts("asf_metadata", "video/x-ms-wmv", facts)
		res.Ranges[0].Kind = "movie header"
		return res, nil
	}
	facts["format"] = "WMA"
	if bitrate > 0 && facts["bitrate_kbps"] == nil {
		facts["bitrate_kbps"] = bitrate
	}
	res := headerFacts("audio_metadata", "audio/x-ms-wma", facts)
	res.Ranges[0].Kind = "audio header"
	return res, nil
}

func parseASFExtDescriptors(buf []byte, facts mediaFacts) {
	le := binary.LittleEndian
	count := int(le.Uint16(buf[:2]))
	if count > 128 {
		count = 128
	}
	pos := 2
	for range count {
		if pos+2 > len(buf) {
			break
		}
		nameLen := int(le.Uint16(buf[pos : pos+2]))
		pos += 2
		if pos+nameLen+4 > len(buf) {
			break
		}
		name := strings.ToLower(decodeUTF16(buf[pos:pos+nameLen], false))
		pos += nameLen
		valType := le.Uint16(buf[pos : pos+2])
		valLen := int(le.Uint16(buf[pos+2 : pos+4]))
		pos += 4
		if pos+valLen > len(buf) {
			break
		}
		val := buf[pos : pos+valLen]
		pos += valLen

		if name == "wm/picture" {
			facts["has_cover_art"] = true
			continue
		}
		var key string
		switch name {
		case "wm/albumtitle":
			key = "album"
		case "wm/albumartist":
			key = "album_artist"
		case "wm/genre":
			key = "genre"
		case "wm/year":
			key = "date"
		case "wm/tracknumber":
			key = "track_number"
		case "wm/partofset":
			key = "disc_number"
		case "wm/composer":
			key = "composer"
		}
		if key != "" && valType == 0 && valLen <= 1024 { // Unicode string
			facts.setTag(key, decodeUTF16(val, false))
		}
	}
}

// sampleCAF parses Apple Core Audio Format (.caf) headers.
func sampleCAF(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	if len(sniff) < 8 || string(sniff[:4]) != "caff" {
		return nil, ErrUnsupportedFile
	}
	be := binary.BigEndian
	facts := mediaFacts{"format": "CAF"}
	pos := int64(8)
	end := mr.Size()
	var gotDesc bool
	var sampleRate float64
	var bytesPerPacket, framesPerPacket uint32
	var dataBytes int64
	var validFrames int64

	for chunks := 0; pos+12 <= end && chunks < 64; chunks++ {
		var hdr [12]byte
		if _, err := mr.ReadAt(hdr[:], pos); err != nil {
			return nil, err
		}
		id := string(hdr[:4])
		size := int64(be.Uint64(hdr[4:12]))
		pos += 12
		if size < 0 {
			if id == "data" {
				dataBytes = end - pos - 4
			}
			break
		}
		if size > end-pos {
			break
		}
		switch id {
		case "desc":
			if size >= 32 {
				var d [32]byte
				if _, err := mr.ReadAt(d[:], pos); err != nil {
					return nil, err
				}
				sampleRate = math.Float64frombits(be.Uint64(d[0:8]))
				codec := strings.ToLower(fourCC(d[8:12]))
				bytesPerPacket = be.Uint32(d[16:20])
				framesPerPacket = be.Uint32(d[20:24])
				ch := be.Uint32(d[24:28])
				bps := be.Uint32(d[28:32])
				if sampleRate > 0 && ch > 0 {
					gotDesc = true
					facts.setAudioParams(codec, ch, uint32(math.Round(sampleRate)), bps, 0)
				}
			}
		case "pakt":
			if size >= 16 {
				var p [16]byte
				if _, err := mr.ReadAt(p[:], pos); err == nil {
					validFrames = int64(be.Uint64(p[8:16]))
				}
			}
		case "data":
			if size > 4 {
				dataBytes = size - 4
			}
		case "info":
			if size >= 4 && size <= 64<<10 {
				buf := make([]byte, size)
				if _, err := mr.ReadAt(buf, pos); err == nil {
					count := int(be.Uint32(buf[:4]))
					off := 4
					for i := 0; i < min(count, 128) && off < len(buf); i++ {
						kEnd := bytes.IndexByte(buf[off:], 0)
						if kEnd < 0 {
							break
						}
						rawKey := string(buf[off : off+kEnd])
						off += kEnd + 1
						vEnd := bytes.IndexByte(buf[off:], 0)
						if vEnd < 0 {
							break
						}
						if key := mediaTag(rawKey); key != "" {
							facts.setTag(key, mediaString(buf[off:off+vEnd]))
						}
						off += vEnd + 1
					}
				}
			}
		}
		pos += size
	}
	if !gotDesc {
		return nil, ErrUnsupportedFile
	}
	if sampleRate > 0 {
		if validFrames > 0 {
			facts["duration_ms"] = uint64(math.Round(float64(validFrames) * 1000 / sampleRate))
		} else if dataBytes > 0 && bytesPerPacket > 0 && framesPerPacket > 0 {
			frames := float64(dataBytes) / float64(bytesPerPacket) * float64(framesPerPacket)
			facts["duration_ms"] = uint64(math.Round(frames * 1000 / sampleRate))
		}
	}
	res := headerFacts("audio_metadata", "audio/x-caf", facts)
	res.Ranges[0].Kind = "audio header"
	return res, nil
}

var wavPackRates = [15]uint32{
	6000, 8000, 9600, 11025, 12000, 16000, 22050, 24000,
	32000, 44100, 48000, 64000, 88200, 96000, 192000,
}

func sampleWavPack(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	if len(sniff) < 32 || string(sniff[:4]) != "wvpk" {
		return nil, ErrUnsupportedFile
	}
	le := binary.LittleEndian
	totalSamples := uint64(le.Uint32(sniff[12:16]))
	flags := le.Uint32(sniff[24:28])
	bps := ((flags & 3) + 1) * 8
	ch := uint32(2)
	if flags&4 != 0 {
		ch = 1
	}
	srIdx := (flags >> 23) & 0x0f
	var sr uint32
	if srIdx < 15 {
		sr = wavPackRates[srIdx]
	}
	facts := mediaFacts{"format": "WavPack"}
	facts.setAudioParams("wavpack", ch, sr, bps, 0)
	if sr > 0 && totalSamples > 0 && totalSamples != 0xffffffff {
		dur := totalSamples * 1000 / uint64(sr)
		facts["duration_ms"] = dur
		if dur > 0 {
			facts["bitrate_kbps"] = uint32(uint64(mr.Size()) * 8 / dur)
		}
	}
	readAPEv2Tail(mr, facts)
	res := headerFacts("audio_metadata", "audio/x-wavpack", facts)
	res.Ranges[0].Kind = "audio header"
	return res, nil
}

func sampleAPE(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	if len(sniff) < 32 || string(sniff[:4]) != "MAC " {
		return nil, ErrUnsupportedFile
	}
	le := binary.LittleEndian
	ver := le.Uint16(sniff[4:6])
	facts := mediaFacts{"format": "Monkey's Audio"}
	var ch, sr, bps uint32
	var totalSamples uint64

	if ver >= 3980 && len(sniff) >= 76 {
		descLen := int(le.Uint32(sniff[8:12]))
		if descLen >= 52 && descLen+24 <= len(sniff) {
			h := sniff[descLen:]
			blocksPerFrame := uint64(le.Uint32(h[4:8]))
			finalBlocks := uint64(le.Uint32(h[8:12]))
			totalFrames := uint64(le.Uint32(h[12:16]))
			bps = uint32(le.Uint16(h[16:18]))
			ch = uint32(le.Uint16(h[18:20]))
			sr = le.Uint32(h[20:24])
			if totalFrames > 0 {
				totalSamples = (totalFrames-1)*blocksPerFrame + finalBlocks
			}
		}
	} else {
		ch = uint32(le.Uint16(sniff[10:12]))
		sr = le.Uint32(sniff[12:16])
		bps = 16
	}
	if sr == 0 || ch == 0 {
		return nil, ErrUnsupportedFile
	}
	facts.setAudioParams("ape", ch, sr, bps, 0)
	if totalSamples > 0 {
		dur := totalSamples * 1000 / uint64(sr)
		facts["duration_ms"] = dur
		if dur > 0 {
			facts["bitrate_kbps"] = uint32(uint64(mr.Size()) * 8 / dur)
		}
	}
	readAPEv2Tail(mr, facts)
	res := headerFacts("audio_metadata", "audio/x-ape", facts)
	res.Ranges[0].Kind = "audio header"
	return res, nil
}

func sampleDSF(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	if len(sniff) < 80 || string(sniff[:4]) != "DSD " || string(sniff[28:32]) != "fmt " {
		return nil, ErrUnsupportedFile
	}
	le := binary.LittleEndian
	metaOff := int64(le.Uint64(sniff[20:28]))
	ch := le.Uint32(sniff[52:56])
	sr := le.Uint32(sniff[56:60])
	bps := le.Uint32(sniff[60:64])
	sampleCount := le.Uint64(sniff[64:72])
	if ch == 0 || sr == 0 {
		return nil, ErrUnsupportedFile
	}
	facts := mediaFacts{"format": "DSF"}
	facts.setAudioParams("dsd", ch, sr, bps, 0)
	if sampleCount > 0 {
		facts["duration_ms"] = sampleCount * 1000 / uint64(sr)
	}
	if metaOff >= 80 && metaOff < mr.Size() {
		_, _ = parseID3v2At(mr, metaOff, mr.Size(), facts)
	}
	res := headerFacts("audio_metadata", "audio/x-dsf", facts)
	res.Ranges[0].Kind = "audio header"
	return res, nil
}

func sampleDFF(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	if len(sniff) < 16 || string(sniff[:4]) != "FRM8" || string(sniff[12:16]) != "DSD " {
		return nil, ErrUnsupportedFile
	}
	be := binary.BigEndian
	facts := mediaFacts{"format": "DSDIFF"}
	pos := int64(16)
	end := mr.Size()
	var sr, ch uint32
	var dsdBytes uint64

	for chunks := 0; pos+12 <= end && chunks < 64; chunks++ {
		var hdr [12]byte
		if _, err := mr.ReadAt(hdr[:], pos); err != nil {
			return nil, err
		}
		id := string(hdr[:4])
		size := int64(be.Uint64(hdr[4:12]))
		pos += 12
		if size < 0 || size > end-pos {
			break
		}
		switch id {
		case "PROP":
			if size >= 4 && size <= 64<<10 {
				buf := make([]byte, size)
				if _, err := mr.ReadAt(buf, pos); err == nil && string(buf[:4]) == "SND " {
					for p := 4; p+12 <= len(buf); {
						cid := string(buf[p : p+4])
						csz := int(be.Uint64(buf[p+4 : p+12]))
						p += 12
						if csz < 0 || p+csz > len(buf) {
							break
						}
						if cid == "FS  " && csz >= 4 {
							sr = be.Uint32(buf[p : p+4])
						} else if cid == "CHNL" && csz >= 2 {
							ch = uint32(be.Uint16(buf[p : p+2]))
						}
						p += csz
					}
				}
			}
		case "DSD ":
			dsdBytes = uint64(size)
		case "ID3 ":
			if size >= 10 {
				_, _ = parseID3v2At(mr, pos, pos+size, facts)
			}
		}
		pos += size
	}
	if sr == 0 || ch == 0 {
		return nil, ErrUnsupportedFile
	}
	facts.setAudioParams("dsd", ch, sr, 1, 0)
	if dsdBytes > 0 {
		facts["duration_ms"] = dsdBytes * 8 * 1000 / (uint64(sr) * uint64(ch))
	}
	res := headerFacts("audio_metadata", "audio/x-dff", facts)
	res.Ranges[0].Kind = "audio header"
	return res, nil
}

func sampleMusepack(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	if len(sniff) < 12 {
		return nil, ErrUnsupportedFile
	}
	facts := mediaFacts{"format": "Musepack"}
	if string(sniff[:4]) == "MPCK" {
		facts.setAudioParams("mpc", 2, 44100, 0, 0)
	} else if string(sniff[:3]) == "MP+" {
		rates := [4]uint32{44100, 48000, 37800, 32000}
		sr := rates[(sniff[10]>>0)&3]
		frames := uint64(binary.LittleEndian.Uint32(sniff[4:8]))
		facts.setAudioParams("mpc", 2, sr, 0, 0)
		if sr > 0 && frames > 0 {
			facts["duration_ms"] = frames * 1152 * 1000 / uint64(sr)
		}
	} else {
		return nil, ErrUnsupportedFile
	}
	readAPEv2Tail(mr, facts)
	res := headerFacts("audio_metadata", "audio/x-musepack", facts)
	res.Ranges[0].Kind = "audio header"
	return res, nil
}
