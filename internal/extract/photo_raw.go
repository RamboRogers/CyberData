// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"strings"
)

func isCR3(sniff []byte) bool {
	return len(sniff) >= 12 && string(sniff[4:8]) == "ftyp" && string(sniff[8:12]) == "crx "
}

func isJXL(sniff []byte) bool {
	if len(sniff) >= 2 && sniff[0] == 0xff && sniff[1] == 0x0a {
		return true
	}
	return len(sniff) >= 12 && bytes.HasPrefix(sniff, []byte{0x00, 0x00, 0x00, 0x0c, 'J', 'X', 'L', ' ', 0x0d, 0x0a, 0x87, 0x0a})
}

func isRawExt(ext string) bool {
	switch ext {
	case "dng", "cr2", "cr3", "nef", "arw", "orf", "rw2", "raf", "pef", "srw":
		return true
	}
	return false
}

func isRawPhoto(ext string, sniff []byte) bool {
	if isCR3(sniff) {
		return true
	}
	if bytes.HasPrefix(sniff, []byte("FUJIFILMCCD-RAW ")) {
		return true
	}
	if len(sniff) >= 4 && (string(sniff[:4]) == "IIRO" || string(sniff[:4]) == "IIRS" || string(sniff[:4]) == "II\x55\x00") {
		return true
	}
	if len(sniff) >= 12 && (string(sniff[:4]) == "II\x2a\x00" || string(sniff[:4]) == "MM\x00\x2a") {
		if string(sniff[8:10]) == "CR" && sniff[10] == 2 {
			return true // Canon CR2
		}
		return isRawExt(ext)
	}
	return false
}

func rawFormatLabel(ext string, sniff []byte) (format, mime string) {
	switch {
	case isCR3(sniff) || ext == "cr3":
		return "CR3", "image/x-canon-cr3"
	case bytes.HasPrefix(sniff, []byte("FUJIFILMCCD-RAW ")) || ext == "raf":
		return "RAF", "image/x-fuji-raf"
	case len(sniff) >= 4 && (string(sniff[:4]) == "IIRO" || string(sniff[:4]) == "IIRS") || ext == "orf":
		return "ORF", "image/x-olympus-orf"
	case len(sniff) >= 4 && string(sniff[:4]) == "II\x55\x00" || ext == "rw2":
		return "RW2", "image/x-panasonic-rw2"
	case len(sniff) >= 12 && string(sniff[8:10]) == "CR" && sniff[10] == 2 || ext == "cr2":
		return "CR2", "image/x-canon-cr2"
	case ext == "dng":
		return "DNG", "image/x-adobe-dng"
	case ext == "nef":
		return "NEF", "image/x-nikon-nef"
	case ext == "arw":
		return "ARW", "image/x-sony-arw"
	case ext == "pef":
		return "PEF", "image/x-pentax-pef"
	case ext == "srw":
		return "SRW", "image/x-samsung-srw"
	default:
		return strings.ToUpper(ext), "image/x-raw"
	}
}

// sampleRAW parses Camera RAW EXIF metadata in pure Go and optionally extracts
// the embedded JPEG preview without any external RAW decoder.
func sampleRAW(mr *MeteredReaderAt, ext string, sniff []byte, b Budget) (*Result, error) {
	switch {
	case isCR3(sniff):
		return sampleCR3(mr, b)
	case bytes.HasPrefix(sniff, []byte("FUJIFILMCCD-RAW ")):
		return sampleRAF(mr, sniff, b)
	default:
		return sampleTIFFRaw(mr, ext, sniff, b)
	}
}

func rawPreviewFromJPEG(mr *MeteredReaderAt, off, length int64, res *Result, orientation int) *Result {
	if off <= 0 || length < 128 || length > 6<<20 || off+length > mr.Size() {
		return res
	}
	buf := make([]byte, length)
	if _, err := mr.ReadAt(buf, off); err != nil {
		return res
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(buf))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxInputImagePixels/cfg.Height {
		return res
	}
	img, err := jpeg.Decode(bytes.NewReader(buf))
	if err != nil {
		return res
	}
	out, err := res.withPreview(img, orientation)
	if err != nil {
		return res
	}
	return out
}

func sampleRAF(mr *MeteredReaderAt, sniff []byte, b Budget) (*Result, error) {
	if len(sniff) < 92 {
		return nil, ErrUnsupportedFile
	}
	be := binary.BigEndian
	jpgOff := int64(be.Uint32(sniff[84:88]))
	jpgLen := int64(be.Uint32(sniff[88:92]))
	facts := map[string]any{"format": "RAF"}
	if cam := mediaString(sniff[28:60]); cam != "" {
		facts["camera_model"] = cam
	}
	orientation := 1
	if jpgOff >= 92 && jpgLen >= 64 && jpgOff+jpgLen <= mr.Size() {
		headLen := min(jpgLen, int64(maxImageHeaderBytes))
		head := make([]byte, headLen)
		if _, err := mr.ReadAt(head, jpgOff); err == nil {
			orientation = photoFacts("jpeg", head, facts)
			if cfg, _, err := image.DecodeConfig(bytes.NewReader(head)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
				facts["width"], facts["height"] = cfg.Width, cfg.Height
			}
		}
	}
	res := headerFacts("raw_metadata", "image/x-fuji-raf", facts)
	if !b.ImageMetadataOnly && jpgLen > 0 {
		return rawPreviewFromJPEG(mr, jpgOff, jpgLen, res, orientation), nil
	}
	return res, nil
}

// sampleTIFFRaw reads TIFF-based RAWs (DNG, CR2, NEF, ARW, ORF, RW2, PEF, SRW).
func sampleTIFFRaw(mr *MeteredReaderAt, ext string, sniff []byte, b Budget) (*Result, error) {
	if len(sniff) < 8 {
		return nil, ErrUnsupportedFile
	}
	var order binary.ByteOrder
	var ifdOff uint32
	switch {
	case string(sniff[:4]) == "II\x2a\x00" || string(sniff[:4]) == "IIRO" || string(sniff[:4]) == "IIRS":
		order = binary.LittleEndian
		ifdOff = order.Uint32(sniff[4:8])
	case string(sniff[:4]) == "II\x55\x00": // Panasonic RW2
		order = binary.LittleEndian
		ifdOff = order.Uint32(sniff[4:8])
	case string(sniff[:4]) == "MM\x00\x2a":
		order = binary.BigEndian
		ifdOff = order.Uint32(sniff[4:8])
	default:
		return nil, ErrUnsupportedFile
	}
	head, _, err := otherPrefix(mr, sniff, maxImageHeaderBytes)
	if err != nil {
		return nil, err
	}
	// Normalize ORF/RW2 magic in a scratch copy so photoFacts recognizes standard TIFF.
	tiffBuf := head
	if string(head[:4]) != "II\x2a\x00" && string(head[:4]) != "MM\x00\x2a" {
		tiffBuf = append([]byte(nil), head...)
		copy(tiffBuf[:4], "II\x2a\x00")
	}
	format, mime := rawFormatLabel(ext, sniff)
	facts := map[string]any{"format": format}
	orientation := photoFacts("tiff", tiffBuf, facts)

	// Walk IFD0, chained IFDs, and SubIFDs within the bounded header for dimensions & best embedded JPEG preview.
	var bestW, bestH int
	var previewOff, previewLen int64
	visited := map[uint32]bool{}

	var inspectIFD func(offset uint32, depth int)
	inspectIFD = func(offset uint32, depth int) {
		if depth > 3 || offset < 8 || visited[offset] || uint64(offset)+2 > uint64(len(tiffBuf)) {
			return
		}
		visited[offset] = true
		count := int(order.Uint16(tiffBuf[offset:]))
		body := tiffBuf[offset+2:]
		if count > 256 || count*12+4 > len(body) {
			return
		}
		var w, h int
		var jpgOff, jpgLen int64
		var subIFDs []uint32

		readUint := func(entry []byte) uint32 {
			kind := order.Uint16(entry[2:4])
			if kind == 3 { // SHORT
				return uint32(order.Uint16(entry[8:10]))
			}
			return order.Uint32(entry[8:12])
		}

		for i := range count {
			e := body[i*12 : (i+1)*12]
			tag := order.Uint16(e[0:2])
			cnt := order.Uint32(e[4:8])
			switch tag {
			case 0x0100: // ImageWidth
				w = int(readUint(e))
			case 0x0101: // ImageLength
				h = int(readUint(e))
			case 0x0201: // JPEGInterchangeFormat
				jpgOff = int64(readUint(e))
			case 0x0202: // JPEGInterchangeFormatLength
				jpgLen = int64(readUint(e))
			case 0x014a: // SubIFDs
				if cnt == 1 {
					subIFDs = append(subIFDs, order.Uint32(e[8:12]))
				} else if cnt > 1 && cnt <= 8 {
					subOff := order.Uint32(e[8:12])
					if uint64(subOff)+uint64(cnt)*4 <= uint64(len(tiffBuf)) {
						for j := uint32(0); j < cnt; j++ {
							subIFDs = append(subIFDs, order.Uint32(tiffBuf[subOff+j*4:]))
						}
					}
				}
			}
		}
		if w > 0 && h > 0 && w*h > bestW*bestH {
			bestW, bestH = w, h
		}
		if jpgOff > 0 && jpgLen > previewLen && jpgLen <= 6<<20 && jpgOff+jpgLen <= mr.Size() {
			previewOff, previewLen = jpgOff, jpgLen
		}
		for _, sub := range subIFDs {
			inspectIFD(sub, depth+1)
		}
		nextIFD := order.Uint32(body[count*12 : count*12+4])
		if nextIFD > 0 {
			inspectIFD(nextIFD, depth+1)
		}
	}
	inspectIFD(ifdOff, 0)

	if bestW > 0 && bestH > 0 {
		facts["width"], facts["height"] = bestW, bestH
	}
	if len(facts) <= 1 {
		return nil, ErrUnsupportedFile
	}
	res := headerFacts("raw_metadata", mime, facts)
	if !b.ImageMetadataOnly && previewLen > 0 {
		return rawPreviewFromJPEG(mr, previewOff, previewLen, res, orientation), nil
	}
	return res, nil
}

// Canon CR3 UUIDs inside moov and top-level boxes
var (
	cr3MetaUUID    = []byte{0x85, 0xc0, 0xb6, 0x87, 0x82, 0x0f, 0x11, 0xe0, 0x81, 0x11, 0xf4, 0xce, 0x46, 0x2b, 0x6a, 0x48}
	cr3PreviewUUID = []byte{0xea, 0xf4, 0x2b, 0x5e, 0x1c, 0x98, 0x4b, 0x88, 0xb9, 0xfb, 0xb7, 0xdc, 0x40, 0x6e, 0x4d, 0x16}
)

// sampleCR3 parses Canon CR3 ISO BMFF containers for EXIF (CMT1/CMT2) and embedded PRVW JPEG preview.
func sampleCR3(mr *MeteredReaderAt, b Budget) (*Result, error) {
	be := binary.BigEndian
	facts := map[string]any{"format": "CR3"}
	orientation := 1
	var previewOff, previewLen int64

	readBox := func(pos, end int64) (kind string, body, boxEnd int64, ok bool) {
		if end-pos < 8 {
			return "", 0, 0, false
		}
		var h [16]byte
		if _, err := mr.ReadAt(h[:8], pos); err != nil {
			return "", 0, 0, false
		}
		kind = string(h[4:8])
		size := int64(be.Uint32(h[:4]))
		body = pos + 8
		if size == 1 {
			if end-pos < 16 {
				return "", 0, 0, false
			}
			if _, err := mr.ReadAt(h[8:], pos+8); err != nil {
				return "", 0, 0, false
			}
			size = int64(be.Uint64(h[8:]))
			body = pos + 16
		} else if size == 0 {
			size = end - pos
		}
		if size < body-pos || size > end-pos {
			return "", 0, 0, false
		}
		return kind, body, pos + size, true
	}

	var walkCR3 func(pos, end int64, depth int)
	walkCR3 = func(pos, end int64, depth int) {
		if depth > 4 {
			return
		}
		for i := 0; pos < end && i < 64; i++ {
			kind, body, boxEnd, ok := readBox(pos, end)
			if !ok {
				return
			}
			pos = boxEnd
			switch kind {
			case "moov":
				walkCR3(body, boxEnd, depth+1)
			case "uuid":
				if boxEnd-body >= 16 {
					var u [16]byte
					if _, err := mr.ReadAt(u[:], body); err == nil {
						if bytes.Equal(u[:], cr3MetaUUID) {
							walkCR3(body+16, boxEnd, depth+1)
						} else if bytes.Equal(u[:], cr3PreviewUUID) {
							walkCR3(body+24, boxEnd, depth+1) // 16-byte UUID + 8-byte header
						}
					}
				}
			case "CMT1", "CMT2":
				n := boxEnd - body
				if n >= 8 && n <= maxImageHeaderBytes {
					buf := make([]byte, n)
					if _, err := mr.ReadAt(buf, body); err == nil {
						if o := photoFacts("tiff", buf, facts); o > 1 {
							orientation = o
						}
						// Extract dimensions from CMT1 TIFF IFD0 if present
						if kind == "CMT1" && facts["width"] == nil {
							extractCR3Dims(buf, facts)
						}
					}
				}
			case "PRVW":
				// PRVW box: 6 bytes padding/unknown + uint16 width + uint16 height + uint16 unknown + uint32 jpegSize + JPEG
				if boxEnd-body >= 16 {
					var ph [16]byte
					if _, err := mr.ReadAt(ph[:], body); err == nil {
						w := int(be.Uint16(ph[6:8]))
						h := int(be.Uint16(ph[8:10]))
						jLen := int64(be.Uint32(ph[12:16]))
						if w > 0 && h > 0 && facts["width"] == nil {
							facts["width"], facts["height"] = w, h
						}
						if jLen > 128 && body+16+jLen <= boxEnd {
							previewOff, previewLen = body+16, jLen
						}
					}
				}
			}
		}
	}
	walkCR3(0, mr.Size(), 0)

	if len(facts) <= 1 && previewLen == 0 {
		return nil, ErrUnsupportedFile
	}
	res := headerFacts("raw_metadata", "image/x-canon-cr3", facts)
	if !b.ImageMetadataOnly && previewLen > 0 {
		return rawPreviewFromJPEG(mr, previewOff, previewLen, res, orientation), nil
	}
	return res, nil
}

func extractCR3Dims(tiff []byte, facts map[string]any) {
	if len(tiff) < 10 {
		return
	}
	var order binary.ByteOrder
	switch string(tiff[:4]) {
	case "II\x2a\x00":
		order = binary.LittleEndian
	case "MM\x00\x2a":
		order = binary.BigEndian
	default:
		return
	}
	off := order.Uint32(tiff[4:8])
	if uint64(off)+2 > uint64(len(tiff)) {
		return
	}
	count := int(order.Uint16(tiff[off:]))
	body := tiff[off+2:]
	if count > 256 || count*12 > len(body) {
		return
	}
	var w, h int
	for i := range count {
		e := body[i*12 : (i+1)*12]
		tag := order.Uint16(e[0:2])
		kind := order.Uint16(e[2:4])
		var val int
		if kind == 3 {
			val = int(order.Uint16(e[8:10]))
		} else {
			val = int(order.Uint32(e[8:12]))
		}
		if tag == 0x0100 {
			w = val
		} else if tag == 0x0101 {
			h = val
		}
	}
	if w > 0 && h > 0 {
		facts["width"], facts["height"] = w, h
	}
}

// sampleJXL reads JPEG XL (.jxl) bare codestream or ISO BMFF container dimensions and EXIF.
func sampleJXL(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	if len(sniff) < 4 {
		return nil, ErrUnsupportedFile
	}
	facts := map[string]any{"format": "jxl"}
	if sniff[0] == 0xff && sniff[1] == 0x0a {
		w, h, ok := parseJXLCodestreamDims(sniff)
		if !ok {
			return nil, ErrUnsupportedFile
		}
		facts["width"], facts["height"] = w, h
		return headerFacts("image_metadata", "image/jxl", facts), nil
	}
	// ISO BMFF JXL container
	be := binary.BigEndian
	pos := int64(0)
	var gotDims bool
	for boxes := 0; pos+8 <= mr.Size() && boxes < 64; boxes++ {
		var h [16]byte
		if _, err := mr.ReadAt(h[:8], pos); err != nil {
			return nil, err
		}
		size := int64(be.Uint32(h[:4]))
		kind := string(h[4:8])
		hdrLen := int64(8)
		if size == 1 {
			if pos+16 > mr.Size() {
				break
			}
			if _, err := mr.ReadAt(h[8:], pos+8); err != nil {
				return nil, err
			}
			size = int64(be.Uint64(h[8:]))
			hdrLen = 16
		} else if size == 0 {
			size = mr.Size() - pos
		}
		if size < hdrLen || size > mr.Size()-pos {
			break
		}
		bodyOff := pos + hdrLen
		bodyLen := size - hdrLen
		pos += size

		switch kind {
		case "jxlc", "jxlp":
			if !gotDims {
				skip := int64(0)
				if kind == "jxlp" {
					skip = 4 // 4-byte index prefix
				}
				if bodyLen-skip >= 4 {
					var cs [32]byte
					n := min(bodyLen-skip, int64(len(cs)))
					if _, err := mr.ReadAt(cs[:n], bodyOff+skip); err == nil {
						if w, ht, ok := parseJXLCodestreamDims(cs[:n]); ok {
							facts["width"], facts["height"] = w, ht
							gotDims = true
						}
					}
				}
			}
		case "Exif":
			if bodyLen >= 12 && bodyLen <= maxImageHeaderBytes {
				buf := make([]byte, bodyLen)
				if _, err := mr.ReadAt(buf, bodyOff); err == nil {
					tiffOff := int(be.Uint32(buf[:4])) + 4
					if tiffOff >= 4 && tiffOff+8 <= len(buf) {
						photoFacts("tiff", buf[tiffOff:], facts)
					}
				}
			}
		}
	}
	if !gotDims && len(facts) <= 1 {
		return nil, ErrUnsupportedFile
	}
	return headerFacts("image_metadata", "image/jxl", facts), nil
}

// parseJXLCodestreamDims decodes the LSB-first JXL SizeHeader after 0xFF 0x0A.
func parseJXLCodestreamDims(b []byte) (int, int, bool) {
	if len(b) < 4 || b[0] != 0xff || b[1] != 0x0a {
		return 0, 0, false
	}
	data := b[2:]
	bitPos := 0
	readBits := func(n int) (uint32, bool) {
		var v uint32
		for i := range n {
			byteIdx := bitPos / 8
			if byteIdx >= len(data) {
				return 0, false
			}
			bit := (data[byteIdx] >> (bitPos % 8)) & 1
			v |= uint32(bit) << i
			bitPos++
		}
		return v, true
	}
	readU32 := func(sel0, sel1, sel2, sel3 int) (uint32, bool) {
		sel, ok := readBits(2)
		if !ok {
			return 0, false
		}
		bits := [4]int{sel0, sel1, sel2, sel3}[sel]
		v, ok := readBits(bits)
		return v + 1, ok
	}
	div8, ok := readBits(1)
	if !ok {
		return 0, 0, false
	}
	var h uint32
	if div8 == 1 {
		v, ok := readBits(5)
		if !ok {
			return 0, 0, false
		}
		h = (v + 1) * 8
	} else {
		h, ok = readU32(9, 13, 18, 30)
		if !ok {
			return 0, 0, false
		}
	}
	ratio, ok := readBits(3)
	if !ok {
		return 0, 0, false
	}
	var w uint32
	switch ratio {
	case 0:
		if div8 == 1 {
			v, ok := readBits(5)
			if !ok {
				return 0, 0, false
			}
			w = (v + 1) * 8
		} else {
			w, ok = readU32(9, 13, 18, 30)
			if !ok {
				return 0, 0, false
			}
		}
	case 1:
		w = h
	case 2:
		w = h * 12 / 10
	case 3:
		w = h * 4 / 3
	case 4:
		w = h * 3 / 2
	case 5:
		w = h * 16 / 9
	case 6:
		w = h * 5 / 4
	case 7:
		w = h * 2
	}
	if w == 0 || h == 0 || w > 1<<24 || h > 1<<24 {
		return 0, 0, false
	}
	return int(w), int(h), true
}
