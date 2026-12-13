// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"encoding/binary"
	"math"
	"slices"
	"strings"
)

// Traverse only structural ISO base media boxes. Seek over media data,
// including a large mdat preceding the movie header, without decoding it.
func sampleMP4(mr *MeteredReaderAt) (*Result, error) {
	facts := map[string]any{}
	var codecs []string
	moov, video := false, false
	remaining := 4096
	var walk func(int64, int64, int) error
	walk = func(pos, end int64, depth int) error {
		if depth > 7 {
			return ErrBudgetExceeded
		}
		be := binary.BigEndian
		for pos < end {
			remaining--
			if remaining < 0 {
				return ErrBudgetExceeded
			}
			var h [16]byte
			if end-pos < 8 {
				return ErrUnsupportedFile
			}
			if _, err := mr.ReadAt(h[:8], pos); err != nil {
				return err
			}
			kind := string(h[4:8])
			size := uint64(be.Uint32(h[:4]))
			body := pos + 8
			switch size {
			case 1:
				if end-pos < 16 {
					return ErrUnsupportedFile
				}
				if _, err := mr.ReadAt(h[8:], body); err != nil {
					return err
				}
				size = be.Uint64(h[8:])
				body += 8
			case 0:
				size = uint64(end - pos)
			}
			if size < uint64(body-pos) || size > uint64(end-pos) {
				return ErrUnsupportedFile
			}
			pos += int64(size)
			switch kind {
			case "moov", "trak", "mdia", "minf", "stbl":
				moov = moov || kind == "moov"
				if err := walk(body, pos, depth+1); err != nil {
					return err
				}
			case "ftyp", "mvhd", "tkhd", "stsd":
				var data [96]byte
				n := min(pos-body, int64(len(data)))
				if _, err := mr.ReadAt(data[:n], body); err != nil {
					return err
				}
				switch kind {
				case "ftyp":
					if n >= 8 {
						facts["major_brand"] = fourCC(data[:4])
					}
				case "mvhd":
					var scale uint32
					var ticks uint64
					switch {
					case n >= 20 && data[0] == 0:
						scale, ticks = be.Uint32(data[12:]), uint64(be.Uint32(data[16:]))
						if ticks == math.MaxUint32 {
							continue
						}
					case n >= 32 && data[0] == 1:
						scale, ticks = be.Uint32(data[20:]), be.Uint64(data[24:])
					}
					if scale > 0 && ticks < math.MaxInt64/1000 {
						facts["duration_ms"] = ticks * 1000 / uint64(scale)
					}
				case "tkhd":
					// Width and height are 16.16 fixed-point track dimensions.
					idx := 76
					if data[0] == 1 {
						idx = 88
					}
					if n >= int64(idx+8) && data[0] <= 1 {
						w, h := be.Uint32(data[idx:])>>16, be.Uint32(data[idx+4:])>>16
						if w > 0 && h > 0 && !video {
							facts["width"], facts["height"] = w, h
							video = true
						}
					}
				case "stsd":
					if n < 8 {
						return ErrUnsupportedFile
					}
					count := be.Uint32(data[4:])
					if count > 64 {
						return ErrBudgetExceeded
					}
					for entry := body + 8; count > 0; count-- {
						if pos-entry < 8 {
							return ErrUnsupportedFile
						}
						if _, err := mr.ReadAt(h[:8], entry); err != nil {
							return err
						}
						length := int64(be.Uint32(h[:4]))
						if length < 8 || length > pos-entry {
							return ErrUnsupportedFile
						}
						codec := fourCC(h[4:8])
						switch codec {
						case "encv", "enca", "drms", "drmi":
							return ErrEncryptedFile
						}
						if codec != "" && len(codecs) < 12 && !slices.Contains(codecs, codec) {
							codecs = append(codecs, codec)
						}
						entry += length
					}
				}
			}
		}
		return nil
	}
	if err := walk(0, mr.Size(), 0); err != nil {
		return nil, err
	}
	if !moov || (len(codecs) == 0 && facts["duration_ms"] == nil && !video) {
		return nil, ErrUnsupportedFile
	}
	mime := "video/mp4"
	switch facts["major_brand"] {
	case "M4A", "M4B":
		mime = "audio/mp4"
	case "qt":
		mime = "video/quicktime"
	}
	if len(codecs) > 0 {
		facts["codecs"] = codecs
	}
	r := headerFacts("mp4_metadata", mime, facts)
	r.Ranges[0].Kind = "movie header"
	return r, nil
}

func fourCC(v []byte) string {
	for _, c := range v {
		if c < 32 || c > 126 {
			return ""
		}
	}
	return strings.TrimSpace(string(v))
}
