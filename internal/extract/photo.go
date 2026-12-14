// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/binary"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Read only the cached header. A missing or malformed tag never prevents
// indexing a decodable image. No original metadata is copied into the JPEG.
func photoFacts(format string, header []byte, facts map[string]any) int {
	switch format {
	case "jpeg":
		header = jpegEXIF(header)
	case "tiff":
	case "webp":
		header = webpEXIF(header)
	case "png":
		header = pngMetadata(header, facts)
	default:
		return 1
	}
	if len(header) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(header[:4]) {
	case "II\x2a\x00":
		order = binary.LittleEndian
	case "MM\x00\x2a":
		order = binary.BigEndian
	default:
		return 1
	}
	// Inspect only the primary directory and its ExifIFD. Never descend
	// into GPS, thumbnails, MakerNotes or other private directories.
	directory := func(offset uint32) []byte {
		if offset < 8 || uint64(offset) > uint64(len(header)-2) {
			return nil
		}
		count := int(order.Uint16(header[offset:]))
		body := header[offset+2:]
		if count > 512 || count > len(body)/12 {
			return nil
		}
		return body[:count*12]
	}
	orientation := 1
	var exif uint32
	for entries := directory(order.Uint32(header[4:])); len(entries) > 0; entries = entries[12:] {
		tag, kind, count := order.Uint16(entries), order.Uint16(entries[2:]), order.Uint32(entries[4:])
		switch tag {
		case 0x0112: // Orientation (SHORT)
			if v := int(order.Uint16(entries[8:])); kind == 3 && count == 1 && v >= 1 && v <= 8 {
				orientation = v
				facts["orientation"] = v
			}
		case 0x8769: // ExifIFDPointer (LONG)
			if kind == 4 && count == 1 {
				exif = order.Uint32(entries[8:])
			}
		case 0x010e, 0x010f, 0x0110, 0x013b, 0x9c9b: // ImageDescription, Make, Model, Artist, XPTitle
			name := "camera_make"
			switch tag {
			case 0x010e:
				name = "description"
			case 0x0110:
				name = "camera_model"
			case 0x013b:
				name = "artist"
			case 0x9c9b:
				name = "title"
			}
			if value := photoString(header, entries, order, tag == 0x9c9b); value != "" {
				facts[name] = value
			}
		}
	}
	for entries := directory(exif); len(entries) > 0; entries = entries[12:] {
		switch order.Uint16(entries) {
		case 0x9003: // DateTimeOriginal, camera-local time
			stamp := photoString(header, entries, order, false)
			if t, err := time.Parse("2006:01:02 15:04:05", stamp); err == nil && t.Year() > 0 {
				facts["captured_at"] = t.Format("2006-01-02T15:04:05")
			}
		case 0xa434: // LensModel
			if lens := photoString(header, entries, order, false); lens != "" {
				facts["lens_model"] = lens
			}
		}
	}
	return orientation
}

func photoString(header, entry []byte, order binary.ByteOrder, wide bool) string {
	kind := order.Uint16(entry[2:])
	n := order.Uint32(entry[4:])
	if n == 0 || n > 256 || (wide && (kind != 1 || n%2 != 0)) || (!wide && kind != 2) {
		return ""
	}
	data := entry[8:12]
	if n > 4 {
		offset := order.Uint32(data)
		if offset < 8 || uint64(offset)+uint64(n) > uint64(len(header)) {
			return ""
		}
		data = header[offset : offset+n]
	}
	data = data[:n]
	var text string
	if wide {
		// XPTitle is UTF-16LE even when the surrounding TIFF is big-endian.
		units := make([]uint16, len(data)/2)
		for i := range units {
			units[i] = binary.LittleEndian.Uint16(data[i*2:])
		}
		text = string(utf16.Decode(units))
	} else {
		text = string(data)
	}
	text = strings.TrimSpace(strings.TrimRight(text, "\x00"))
	for _, r := range text {
		if !unicode.IsPrint(r) || r == utf8.RuneError {
			return ""
		}
	}
	return text
}

func jpegOrientation(data []byte) int {
	return photoFacts("jpeg", data, map[string]any{})
}

func jpegEXIF(data []byte) []byte {
	if len(data) < 2 || data[0] != 0xff || data[1] != 0xd8 {
		return nil
	}
	for data = data[2:]; len(data) >= 4 && data[0] == 0xff; {
		if data[1] == 0xff {
			data = data[1:]
			continue
		}
		n := int(binary.BigEndian.Uint16(data[2:4]))
		if n < 2 || n+2 > len(data) || data[1] == 0xda || data[1] == 0xd9 {
			break
		}
		segment := data[4 : n+2]
		if data[1] == 0xe1 && bytes.HasPrefix(segment, []byte("Exif\x00\x00")) {
			return segment[6:]
		}
		data = data[n+2:]
	}
	return nil
}

func webpEXIF(data []byte) []byte {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return nil
	}
	le := binary.LittleEndian
	for pos := 12; pos+8 <= len(data); {
		id := string(data[pos : pos+4])
		size := int(le.Uint32(data[pos+4 : pos+8]))
		pos += 8
		if size < 0 || size > len(data)-pos {
			break
		}
		if id == "EXIF" {
			payload := data[pos : pos+size]
			return bytes.TrimPrefix(payload, []byte("Exif\x00\x00"))
		}
		pos += size + (size & 1)
	}
	return nil
}

// webpEXIFAt walks RIFF/WEBP chunks via MeteredReaderAt, skipping VP8/VP8L pixel data
// so a trailing EXIF chunk at the end of a large WebP is found with minimal reads.
func webpEXIFAt(mr *MeteredReaderAt) []byte {
	if mr.Size() < 20 {
		return nil
	}
	var head [12]byte
	if _, err := mr.ReadAt(head[:], 0); err != nil || string(head[:4]) != "RIFF" || string(head[8:12]) != "WEBP" {
		return nil
	}
	le := binary.LittleEndian
	pos := int64(12)
	for chunks := 0; pos+8 <= mr.Size() && chunks < 64; chunks++ {
		var ch [8]byte
		if _, err := mr.ReadAt(ch[:], pos); err != nil {
			return nil
		}
		id := string(ch[:4])
		size := int64(le.Uint32(ch[4:8]))
		pos += 8
		if size < 0 || size > mr.Size()-pos {
			return nil
		}
		if id == "EXIF" && size >= 8 && size <= maxImageHeaderBytes {
			buf := make([]byte, size)
			if _, err := mr.ReadAt(buf, pos); err != nil {
				return nil
			}
			return bytes.TrimPrefix(buf, []byte("Exif\x00\x00"))
		}
		pos += size + (size & 1)
	}
	return nil
}

func pngMetadata(data []byte, facts map[string]any) []byte {
	if len(data) < 8 || !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
		return nil
	}
	be := binary.BigEndian
	var exif []byte
	for pos := 8; pos+12 <= len(data); {
		size := int(be.Uint32(data[pos : pos+4]))
		kind := string(data[pos+4 : pos+8])
		pos += 8
		if size < 0 || size+4 > len(data)-pos {
			break
		}
		body := data[pos : pos+size]
		pos += size + 4 // skip CRC
		switch kind {
		case "eXIf":
			if exif == nil {
				exif = bytes.TrimPrefix(body, []byte("Exif\x00\x00"))
			}
		case "tEXt":
			if nul := bytes.IndexByte(body, 0); nul > 0 && nul < len(body)-1 && len(body) <= 1024 {
				pngApplyText(string(body[:nul]), decodeLatin1(body[nul+1:]), facts)
			}
		case "iTXt":
			if nul := bytes.IndexByte(body, 0); nul > 0 && nul+5 < len(body) && body[nul+1] == 0 && len(body) <= 1024 {
				// Uncompressed iTXt: key \0 compFlag(0) compMethod(0) lang \0 transKey \0 utf8text
				rest := body[nul+3:]
				if i := bytes.IndexByte(rest, 0); i >= 0 {
					rest = rest[i+1:]
					if j := bytes.IndexByte(rest, 0); j >= 0 {
						pngApplyText(string(body[:nul]), mediaString(rest[j+1:]), facts)
					}
				}
			}
		case "IDAT", "IEND":
			return exif
		}
	}
	return exif
}

func pngApplyText(key, val string, facts map[string]any) {
	if val == "" {
		return
	}
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "title":
		if facts["title"] == nil {
			facts["title"] = val
		}
	case "author":
		if facts["artist"] == nil {
			facts["artist"] = val
		}
	case "description":
		if facts["description"] == nil {
			facts["description"] = val
		}
	case "creation time":
		if facts["date"] == nil {
			facts["date"] = val
		}
	}
}
