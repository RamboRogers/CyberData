// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"math"
	"math/bits"
	"time"
)

// https://www.matroska.org/technical/elements.html
const (
	ebmlHeader  = 0x1a45dfa3
	mkvSegment  = 0x18538067
	mkvInfo     = 0x1549a966
	mkvSeekHead = 0x114d9b74
	mkvTracks   = 0x1654ae6b
	mkvTags     = 0x1254c367
	mkvCluster  = 0x1f43b675
)

type ebmlElement struct {
	id         uint64
	start, end int64
}

// Only descend into known metadata containers. Cap the number of elements
// separately from the aggregate byte limit and bound all seeks to the parent.
type ebmlReader struct {
	source    *MeteredReaderAt
	remaining int
	err       error
}

func (r *ebmlReader) read(e ebmlElement, limit int64) []byte {
	if r.err != nil || e.end-e.start > limit {
		return nil
	}
	buf := make([]byte, e.end-e.start)
	_, r.err = r.source.ReadAt(buf, e.start)
	return buf
}

func ebmlUint(b []byte) uint64 {
	var n uint64
	for _, v := range b {
		n = n<<8 | uint64(v)
	}
	return n
}

func (r *ebmlReader) number(e ebmlElement) uint64 {
	if e.end-e.start > 8 {
		r.err = ErrUnsupportedFile
	}
	return ebmlUint(r.read(e, 8))
}

func (r *ebmlReader) float(e ebmlElement) float64 {
	n := r.number(e)
	switch e.end - e.start {
	case 4:
		return float64(math.Float32frombits(uint32(n)))
	case 8:
		return math.Float64frombits(n)
	}
	r.err = ErrUnsupportedFile
	return 0
}

func (r *ebmlReader) element(pos, end int64) ebmlElement {
	r.remaining--
	if r.remaining < 0 {
		r.err = ErrBudgetExceeded
		return ebmlElement{}
	}
	// One bounded read for the variable-length ID (1-4 bytes) and size
	// (1-8 bytes). Only the size loses its leading width marker.
	var header [12]byte
	n := min(int64(len(header)), end-pos)
	if _, r.err = r.source.ReadAt(header[:n], pos); r.err != nil {
		return ebmlElement{}
	}
	idLen := 1 + bits.LeadingZeros8(header[0])
	if idLen > 4 || int64(idLen) >= n {
		r.err = ErrUnsupportedFile
		return ebmlElement{}
	}
	id := ebmlUint(header[:idLen])
	sizeLen := 1 + bits.LeadingZeros8(header[idLen])
	if sizeLen > 8 || int64(idLen+sizeLen) > n {
		r.err = ErrUnsupportedFile
		return ebmlElement{}
	}
	header[idLen] &= 0xff >> sizeLen
	size := int64(ebmlUint(header[idLen : idLen+sizeLen]))
	pos += int64(idLen + sizeLen)
	if size == 1<<(7*sizeLen)-1 {
		if id != mkvSegment && id != mkvCluster {
			r.err = ErrUnsupportedFile
			return ebmlElement{}
		}
		size = end - pos
	}
	if size > end-pos {
		r.err = ErrUnsupportedFile
		return ebmlElement{}
	}
	return ebmlElement{id, pos, pos + size}
}

func (r *ebmlReader) children(parent ebmlElement) []ebmlElement {
	var children []ebmlElement
	clusters := 0
	for pos := parent.start; pos < parent.end && r.err == nil; {
		e := r.element(pos, parent.end)
		if r.err != nil {
			break
		}
		pos = e.end
		if e.id == mkvCluster {
			// A movie may have thousands of clusters over a slow NAS mount.
			// Allow late metadata on short files without walking the movie.
			clusters++
			if clusters > 8 {
				break
			}
		} else {
			children = append(children, e)
		}
	}
	return children
}

// Matroska writers can put global tags at the end of a long movie. Use
// a single checked, segment-relative seek. Never chase secondary indexes.
func (r *ebmlReader) metadata(segment ebmlElement) []ebmlElement {
	items := r.children(segment)
	var head ebmlElement
	for _, e := range items {
		if e.id == mkvTags {
			return items
		}
		if e.id == mkvSeekHead && head.id == 0 {
			head = e
		}
	}
	for _, entry := range r.children(head) {
		if entry.id != 0x4dbb {
			continue
		}
		var target uint64
		offset := uint64(segment.end - segment.start)
		for _, field := range r.children(entry) {
			switch field.id {
			case 0x53ab:
				target = r.number(field)
			case 0x53ac:
				offset = r.number(field)
			}
		}
		if r.err == nil && target == mkvTags && offset < uint64(segment.end-segment.start) {
			if e := r.element(segment.start+int64(offset), segment.end); e.id == mkvTags {
				items = append(items, e)
			}
			break
		}
	}
	return items
}

func sampleMatroska(mr *MeteredReaderAt) (*Result, error) {
	r := ebmlReader{source: mr, remaining: 4096}
	facts := mediaFacts{}
	var doc string
	var segment ebmlElement
	for _, e := range r.children(ebmlElement{end: mr.Size()}) {
		switch e.id {
		case ebmlHeader:
			for _, h := range r.children(e) {
				if h.id == 0x4282 { // DocType
					doc = mediaString(r.read(h, 32))
				}
			}
		case mkvSegment:
			segment = e
		}
		if segment.id != 0 {
			break
		}
	}
	if r.err != nil {
		return nil, r.err
	}
	if (doc != "matroska" && doc != "webm") || segment.id == 0 {
		return nil, ErrUnsupportedFile
	}

	for _, e := range r.metadata(segment) {
		switch e.id {
		case mkvInfo:
			r.info(e, facts)
		case mkvTracks:
			for _, track := range r.children(e) {
				if track.id == 0xae { // TrackEntry
					facts.addTrack(r.track(track))
				}
			}
		case mkvTags:
			for _, tag := range r.children(e) {
				if tag.id == 0x7373 {
					r.tags(tag, facts)
				}
			}
		}
		if r.err != nil {
			return nil, r.err
		}
	}
	if r.err != nil {
		return nil, r.err
	}
	if facts["codecs"] == nil || facts["video_tracks"] == nil && facts["audio_tracks"] == nil {
		return nil, ErrUnsupportedFile
	}
	mime := "video/"
	if facts["video_tracks"] == nil {
		mime = "audio/"
	}
	if doc == "webm" {
		mime += "webm"
		facts["format"] = "WebM"
	} else {
		mime += "x-matroska"
		facts["format"] = "Matroska"
	}
	result := headerFacts("matroska_metadata", mime, facts)
	result.Ranges[0].Kind = "movie header"
	return result, nil
}

func (r *ebmlReader) info(info ebmlElement, facts mediaFacts) {
	scale := uint64(1_000_000)
	var duration float64
	for _, e := range r.children(info) {
		switch e.id {
		case 0x7ba9:
			if title := mediaString(r.read(e, 512)); title != "" {
				facts["title"] = title
			}
		case 0x4461: // DateUTC is nanoseconds relative to 2001-01-01.
			if e.end-e.start == 8 && facts["date"] == nil {
				facts["date"] = time.Unix(978307200, int64(r.number(e))).UTC().Format(time.RFC3339)
			}
		case 0x2ad7b1:
			scale = r.number(e)
		case 0x4489:
			duration = r.float(e)
		}
	}
	if ms := duration * float64(scale) / 1_000_000; ms > 0 && ms < math.MaxInt64 {
		facts["duration_ms"] = uint64(math.Round(ms))
	}
}

func (r *ebmlReader) track(entry ebmlElement) mediaTrack {
	var t mediaTrack
	for _, e := range r.children(entry) {
		switch e.id {
		case 0x83:
			switch r.number(e) {
			case 1:
				t.kind = "video"
			case 2:
				t.kind = "audio"
			case 17:
				t.kind = "subtitle"
			}
		case 0x86:
			t.codec = mediaString(r.read(e, 64))
		case 0x22b59c, 0x22b59d:
			if e.id == 0x22b59d || t.language == "" {
				t.language = mediaString(r.read(e, 32))
			}
		case 0xe0, 0xe1: // Video / Audio
			for _, field := range r.children(e) {
				switch field.id {
				case 0xb0, 0xba, 0x9f:
					n := r.number(field)
					if n > math.MaxUint32 {
						r.err = ErrUnsupportedFile
						return t
					}
					switch field.id {
					case 0xb0:
						t.width = uint32(n)
					case 0xba:
						t.height = uint32(n)
					case 0x9f:
						t.channels = uint32(n)
					}
				case 0xb5:
					if hz := r.float(field); hz > 0 && hz <= math.MaxUint32 {
						t.rate = uint32(hz)
					}
				}
			}
		case 0x6d80: // ContentEncodings
			for _, enc := range r.children(e) {
				if enc.id == 0x6240 {
					for _, field := range r.children(enc) {
						if field.id == 0x5035 || field.id == 0x5033 && r.number(field) == 1 {
							r.err = ErrEncryptedFile
							return t
						}
					}
				}
			}
		}
	}
	return t
}

func (r *ebmlReader) tags(tag ebmlElement, facts mediaFacts) {
	items := r.children(tag)
	for _, item := range items {
		if item.id == 0x63c0 { // Targets: skip tags limited to a particular track, chapter or attachment.
			for _, target := range r.children(item) {
				switch target.id {
				case 0x63c5, 0x63c9, 0x63c4, 0x63c6:
					return
				}
			}
		}
	}
	for _, item := range items {
		if item.id != 0x67c8 { // SimpleTag
			continue
		}
		var key string
		var value ebmlElement
		for _, field := range r.children(item) {
			switch field.id {
			case 0x45a3:
				key = mediaTag(mediaString(r.read(field, 64)))
			case 0x4487:
				value = field
			}
		}
		if key != "" && value.id != 0 {
			if text := mediaString(r.read(value, 512)); text != "" {
				facts[key] = text
			}
		}
	}
}
