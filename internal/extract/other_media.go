// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/binary"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type mediaTrack struct {
	kind, codec, language string
	width, height         uint32
	channels, rate        uint32
}

// Keep one representative set of dimensions and audio parameters. Additional
// tracks contribute to counts, languages and codecs without growing the result
// in proportion to an arbitrary number of tracks.
type mediaFacts map[string]any

func (f mediaFacts) addTrack(t mediaTrack) {
	if t.kind != "" {
		key := t.kind + "_tracks"
		n, _ := f[key].(int)
		f[key] = n + 1
		if t.codec != "" && f[t.kind+"_codec"] == nil {
			f[t.kind+"_codec"] = t.codec
		}
	}
	if (t.kind == "video" || t.kind == "") && t.width > 0 && t.height > 0 && f["width"] == nil {
		f["width"], f["height"] = t.width, t.height
	}
	if t.kind == "audio" {
		if t.channels > 0 && f["audio_channels"] == nil {
			f["audio_channels"] = t.channels
		}
		if t.rate > 0 && f["sample_rate_hz"] == nil {
			f["sample_rate_hz"] = t.rate
		}
	}
	if t.language != "und" {
		f.addValue("languages", t.language)
	}
	f.addValue("codecs", t.codec)
}

func (f mediaFacts) addValue(key, value string) {
	values, _ := f[key].([]string)
	if value != "" && len(values) < 12 && !slices.Contains(values, value) {
		f[key] = append(values, value)
	}
}

// Select only descriptive fields. Never project a generic tag dictionary,
// location, comments, attachments or other binary fields into search.
func mediaTag(key string) string {
	key = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(key)), "com.apple.quicktime.")
	switch key {
	case "title", "artist", "album", "genre", "date", "composer":
		return key
	case "album_artist", "albumartist", "album artist", "band":
		return "album_artist"
	case "date_released", "date_recorded", "creationdate", "creation_time", "year", "originaldate", "originalyear":
		return "date"
	case "tracknumber", "track", "track_number", "part_number":
		return "track_number"
	case "discnumber", "disc", "disc_number", "partofset", "set":
		return "disc_number"
	}
	return ""
}

func (f mediaFacts) setTag(key, value string) {
	if key == "" || value == "" || f[key] != nil {
		return
	}
	if len(value) > 512 {
		value = value[:512]
	}
	f[key] = value
}

func (f mediaFacts) setAudioParams(codec string, channels, sampleRate, bitDepth, bitrateKbps uint32) {
	if codec != "" {
		f.addTrack(mediaTrack{kind: "audio", codec: codec, channels: channels, rate: sampleRate})
	} else {
		if channels > 0 && f["audio_channels"] == nil {
			f["audio_channels"] = channels
		}
		if sampleRate > 0 && f["sample_rate_hz"] == nil {
			f["sample_rate_hz"] = sampleRate
		}
	}
	if bitDepth > 0 && f["bit_depth"] == nil {
		f["bit_depth"] = bitDepth
	}
	if bitrateKbps > 0 && f["bitrate_kbps"] == nil {
		f["bitrate_kbps"] = bitrateKbps
	}
}

func mediaString(data []byte) string {
	data = bytes.TrimRight(data, "\x00")
	if !utf8.Valid(data) {
		return ""
	}
	s := strings.TrimSpace(string(data))
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ""
		}
	}
	return s
}

var quickTimeTags = map[string]string{
	"\xa9nam": "title", "\xa9ART": "artist", "aART": "album_artist",
	"\xa9alb": "album", "\xa9gen": "genre", "\xa9day": "date", "\xa9wrt": "composer",
}

// Older QuickTime movies sometimes begin with the media or movie atom.
func movieSignature(ext string, sniff []byte) bool {
	if len(sniff) < 12 {
		return false
	}
	switch string(sniff[4:8]) {
	case "ftyp":
		return true
	case "mdat", "moov", "wide", "free":
		return ext == "mov"
	}
	return false
}

type mp4Reader struct {
	source    *MeteredReaderAt
	facts     mediaFacts
	layout    movieLayout
	remaining int
	created   uint64
}

// Traverse only structural ISO base media boxes. Seek over media data,
// including a large mdat preceding the movie header, without decoding it.
func sampleMP4(mr *MeteredReaderAt) (*Result, error) {
	facts := mediaFacts{}
	r := mp4Reader{source: mr, facts: facts, remaining: 4096}
	if err := r.walk(0, mr.Size(), "", nil, 0); err != nil {
		return nil, err
	}
	if r.layout.moovEnd == 0 || (facts["codecs"] == nil && facts["duration_ms"] == nil && facts["width"] == nil) {
		return nil, ErrUnsupportedFile
	}
	// Movie header creation time is seconds since 1904, often zero when absent.
	if r.created > 0 && r.created < 1<<34 && facts["date"] == nil {
		facts["date"] = time.Unix(int64(r.created)-2082844800, 0).UTC().Format(time.RFC3339)
	}
	mime := "video/mp4"
	facts["format"] = "MP4"
	brand, _ := facts["major_brand"].(string)
	switch {
	case brand == "M4A" || brand == "M4B" || brand == "M4R":
		mime, facts["format"] = "audio/mp4", brand
	case brand == "qt" || brand == "":
		mime, facts["format"] = "video/quicktime", "MOV"
	case brand == "M4V":
		facts["format"] = "M4V"
	case strings.HasPrefix(brand, "3gp"):
		mime, facts["format"] = "video/3gpp", "3GP"
	case strings.HasPrefix(brand, "3g2"):
		mime, facts["format"] = "video/3gpp2", "3G2"
	case strings.EqualFold(brand, "f4v"):
		facts["format"] = "F4V"
	}
	if facts["audio_tracks"] != nil && facts["video_tracks"] == nil && facts["width"] == nil {
		mime = "audio/mp4"
	}
	result := headerFacts("mp4_metadata", mime, facts)
	result.Ranges[0].Kind = "movie header"
	result.movie = r.layout
	return result, nil
}

type mp4Box struct {
	kind      string
	body, end int64
}

// Check the full box against its parent before seeking or reading any field.
func (r *mp4Reader) box(pos, end int64) (mp4Box, error) {
	r.remaining--
	if r.remaining < 0 {
		return mp4Box{}, ErrBudgetExceeded
	}
	var h [8]byte
	if end-pos < 8 {
		return mp4Box{}, ErrUnsupportedFile
	}
	if _, err := r.source.ReadAt(h[:], pos); err != nil {
		return mp4Box{}, err
	}
	b := mp4Box{kind: string(h[4:]), body: pos + 8}
	size := uint64(binary.BigEndian.Uint32(h[:4]))
	switch size {
	case 1:
		if end-pos < 16 {
			return mp4Box{}, ErrUnsupportedFile
		}
		if _, err := r.source.ReadAt(h[:], b.body); err != nil {
			return mp4Box{}, err
		}
		size = binary.BigEndian.Uint64(h[:])
		b.body += 8
	case 0:
		size = uint64(end - pos)
	}
	if size < uint64(b.body-pos) || size > uint64(end-pos) {
		return mp4Box{}, ErrUnsupportedFile
	}
	b.end = pos + int64(size)
	return b, nil
}

func (r *mp4Reader) walk(pos, end int64, parent string, track *mediaTrack, depth int) error {
	if depth > 7 {
		return ErrBudgetExceeded
	}
	var keys map[uint32]string
	for pos < end {
		if parent == "udta" && end-pos == 4 {
			break // QuickTime user data can end with a zero size.
		}
		b, err := r.box(pos, end)
		if err != nil {
			return err
		}
		if depth == 0 {
			if b.kind == "mdat" && r.layout.mdatEnd == 0 {
				r.layout.mdat, r.layout.mdatEnd = pos, b.end
			}
			if b.kind == "moov" && r.layout.moovEnd == 0 {
				r.layout.moov, r.layout.moovEnd = pos, b.end
			}
		}
		pos = b.end
		switch b.kind {
		case "moov", "mdia", "minf", "stbl", "udta", "meta":
			if b.kind == "meta" && b.end-b.body >= 4 {
				// ISO meta has version/flags. Older QuickTime has child atoms directly.
				var flags [4]byte
				if _, err := r.source.ReadAt(flags[:], b.body); err != nil {
					return err
				}
				if binary.BigEndian.Uint32(flags[:]) == 0 {
					b.body += 4
				}
			}
			err = r.walk(b.body, b.end, b.kind, track, depth+1)
		case "trak":
			var tr mediaTrack
			err = r.walk(b.body, b.end, b.kind, &tr, depth+1)
			r.facts.addTrack(tr)
		case "keys":
			if parent == "meta" && track == nil {
				keys, err = mp4Keys(r.source, b.body, b.end)
			}
		case "ilst":
			if parent == "meta" && track == nil {
				err = r.tags(b.body, b.end, keys)
			}
		case "pssh":
			return ErrEncryptedFile
		case "stsd":
			if track != nil {
				err = r.descriptions(b, track)
			}
		case "ftyp", "mvhd", "tkhd", "mdhd", "hdlr":
			err = r.header(b, parent, track)
		default:
			// Legacy QuickTime user data carries a length, language and text.
			if key := quickTimeTags[b.kind]; key != "" && parent == "udta" && track == nil && b.end-b.body >= 4 && b.end-b.body <= 516 {
				field := make([]byte, b.end-b.body)
				if _, err := r.source.ReadAt(field, b.body); err != nil {
					return err
				}
				if text := mediaString(field[4:]); text != "" && int(binary.BigEndian.Uint16(field[:2])) == len(field)-4 {
					r.facts[key] = text
				}
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *mp4Reader) header(b mp4Box, parent string, t *mediaTrack) error {
	var data [96]byte
	n := min(b.end-b.body, int64(len(data)))
	if _, err := r.source.ReadAt(data[:n], b.body); err != nil {
		return err
	}
	be := binary.BigEndian
	switch b.kind {
	case "ftyp":
		if n >= 8 {
			r.facts["major_brand"] = fourCC(data[:4])
		}
	case "mvhd":
		var scale uint32
		var ticks uint64
		switch {
		case n >= 20 && data[0] == 0:
			r.created = uint64(be.Uint32(data[4:]))
			scale, ticks = be.Uint32(data[12:]), uint64(be.Uint32(data[16:]))
			if ticks == math.MaxUint32 {
				return nil
			}
		case n >= 32 && data[0] == 1:
			r.created = be.Uint64(data[4:])
			scale, ticks = be.Uint32(data[20:]), be.Uint64(data[24:])
		}
		if scale > 0 && ticks < math.MaxInt64/1000 {
			r.facts["duration_ms"] = ticks * 1000 / uint64(scale)
		}
	case "tkhd":
		// Width and height are 16.16 fixed-point track dimensions.
		idx := 76
		if data[0] == 1 {
			idx = 88
		}
		if t != nil && n >= int64(idx+8) && data[0] <= 1 {
			t.width, t.height = be.Uint32(data[idx:])>>16, be.Uint32(data[idx+4:])>>16
		}
	case "mdhd":
		idx := 20
		if data[0] == 1 {
			idx = 32
		}
		if t != nil && n >= int64(idx+2) && data[0] <= 1 {
			t.language = mp4Language(be.Uint16(data[idx:]))
		}
	case "hdlr":
		if t != nil && parent == "mdia" && n >= 12 {
			switch string(data[8:12]) {
			case "vide":
				t.kind = "video"
			case "soun":
				t.kind = "audio"
			case "text", "sbtl", "subt", "clcp":
				t.kind = "subtitle"
			}
		}
	}
	return nil
}

func (r *mp4Reader) descriptions(b mp4Box, t *mediaTrack) error {
	if b.end-b.body < 8 {
		return ErrUnsupportedFile
	}
	var data [28]byte
	if _, err := r.source.ReadAt(data[:8], b.body); err != nil {
		return err
	}
	be := binary.BigEndian
	count := be.Uint32(data[4:8])
	if count > 64 {
		return ErrBudgetExceeded
	}
	for pos := b.body + 8; count > 0; count-- {
		entry, err := r.box(pos, b.end)
		if err != nil {
			return err
		}
		pos = entry.end
		codec := fourCC([]byte(entry.kind))
		switch codec {
		case "encv", "enca", "drms", "drmi", "encs", "enct":
			return ErrEncryptedFile
		}
		r.facts.addValue("codecs", codec)
		if t.codec != "" {
			continue
		}
		t.codec = codec
		if t.kind == "audio" && entry.end-entry.body >= 28 {
			if _, err := r.source.ReadAt(data[:], entry.body); err != nil {
				return err
			}
			if be.Uint16(data[8:]) <= 1 {
				t.channels = uint32(be.Uint16(data[16:]))
				t.rate = uint32(be.Uint16(data[24:]))
			}
		}
	}
	return nil
}

func mp4Language(packed uint16) string {
	var language [3]byte
	for i := range language {
		b := byte(packed >> (10 - 5*i) & 31)
		if b < 1 || b > 26 {
			return ""
		}
		language[i] = b + 96
	}
	return string(language[:])
}

// Modern QuickTime keys refer to corresponding ilst items by a 1-based index.
func mp4Keys(mr *MeteredReaderAt, pos, end int64) (map[uint32]string, error) {
	if end-pos < 8 {
		return nil, ErrUnsupportedFile
	}
	var h [8]byte
	if _, err := mr.ReadAt(h[:], pos); err != nil {
		return nil, err
	}
	keys := make(map[uint32]string)
	pos += 8
	count := binary.BigEndian.Uint32(h[4:])
	for i := uint32(1); i <= min(count, 128); i++ {
		if end-pos < 8 {
			return nil, ErrUnsupportedFile
		}
		if _, err := mr.ReadAt(h[:], pos); err != nil {
			return nil, err
		}
		n := int64(binary.BigEndian.Uint32(h[:4]))
		if n < 8 || n > end-pos {
			return nil, ErrUnsupportedFile
		}
		if string(h[4:]) == "mdta" && n <= 136 {
			name := make([]byte, n-8)
			if _, err := mr.ReadAt(name, pos+8); err != nil {
				return nil, err
			}
			keys[i] = mediaTag(string(name))
		}
		pos += n
	}
	return keys, nil
}

func (r *mp4Reader) tags(pos, end int64, keys map[uint32]string) error {
	for i := 0; pos < end && i < 128; i++ {
		item, err := r.box(pos, end)
		if err != nil {
			return err
		}
		pos = item.end
		if item.kind == "covr" {
			r.facts["has_cover_art"] = true
			continue
		}
		if (item.kind == "trkn" || item.kind == "disk" || item.kind == "gnre") && item.end-item.body >= 16 {
			field, err := r.box(item.body, item.end)
			if err != nil {
				return err
			}
			n := field.end - field.body
			if field.kind == "data" && n >= 10 && n <= 32 {
				var value [32]byte
				if _, err := r.source.ReadAt(value[:n], field.body); err != nil {
					return err
				}
				switch item.kind {
				case "trkn":
					if n >= 12 {
						var total uint16
						if n >= 14 {
							total = binary.BigEndian.Uint16(value[12:14])
						}
						if num := binary.BigEndian.Uint16(value[10:12]); num > 0 {
							r.facts.setTag("track_number", formatTrackNumber(num, total))
						}
					}
				case "disk":
					if n >= 12 {
						var total uint16
						if n >= 14 {
							total = binary.BigEndian.Uint16(value[12:14])
						}
						if num := binary.BigEndian.Uint16(value[10:12]); num > 0 {
							r.facts.setTag("disc_number", formatTrackNumber(num, total))
						}
					}
				case "gnre":
					if g := binary.BigEndian.Uint16(value[8:10]); g > 0 {
						r.facts.setTag("genre", id3v1GenreName(int(g)-1))
					}
				}
			}
			continue
		}
		key := quickTimeTags[item.kind]
		if key == "" {
			key = keys[binary.BigEndian.Uint32([]byte(item.kind))]
		}
		if key == "" || item.end-item.body < 16 || r.facts[key] != nil {
			continue
		}
		field, err := r.box(item.body, item.end)
		if err != nil {
			return err
		}
		n := field.end - field.body
		if field.kind != "data" || n < 8 || n > 520 {
			continue
		}
		value := make([]byte, n)
		if _, err := r.source.ReadAt(value, field.body); err != nil {
			return err
		}
		if binary.BigEndian.Uint32(value[:4]) == 1 {
			if text := mediaString(value[8:]); text != "" {
				r.facts[key] = text
			}
		}
	}
	return nil
}

func fourCC(v []byte) string {
	for _, c := range v {
		if c < 32 || c > 126 {
			return ""
		}
	}
	return strings.TrimSpace(string(v))
}
