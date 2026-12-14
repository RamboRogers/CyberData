// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"encoding/binary"
	"image"
)

func isHEIF(sniff []byte) bool { return heifFormat(sniff) != "" }

func heifFormat(sniff []byte) string {
	if len(sniff) < 16 || string(sniff[4:8]) != "ftyp" {
		return ""
	}
	switch string(sniff[8:12]) {
	case "heic", "heix", "heim", "heis":
		return "heic"
	case "avif", "avis":
		return "avif"
	case "mif1", "msf1":
		return "heif"
	}
	return ""
}

// HEIF uses the same top-level boxes as MP4. Bypass media data, then
// inspect only the primary image's property associations. A file can
// also contain thumbnails, auxiliary images and tiles of other sizes.
func sampleHEIF(mr *MeteredReaderAt, prefix []byte) (*Result, error) {
	format := heifFormat(prefix)
	read := func(buf []byte, pos int64) error {
		if pos < int64(len(prefix)) {
			n := copy(buf, prefix[pos:])
			pos += int64(n)
			buf = buf[n:]
		}
		_, err := mr.ReadAt(buf, pos)
		return err
	}
	pos := int64(0)
	for range 128 {
		var h [16]byte
		if mr.Size()-pos < 8 {
			return nil, ErrMalformedImage
		}
		if err := read(h[:8], pos); err != nil {
			return nil, err
		}
		size := int64(binary.BigEndian.Uint32(h[:4]))
		header := int64(8)
		if size == 1 {
			if err := read(h[8:], pos+8); err != nil {
				return nil, err
			}
			size, header = int64(binary.BigEndian.Uint64(h[8:])), 16
		}
		if size < header || size > mr.Size()-pos {
			return nil, ErrMalformedImage
		}
		if string(h[4:8]) != "meta" {
			pos += size
			continue
		}
		if size-header > maxImageHeaderBytes {
			return nil, ErrBudgetExceeded
		}
		meta := make([]byte, size-header)
		if err := read(meta, pos+header); err != nil {
			return nil, err
		}
		dims := heifPrimaryDimensions(meta)
		if dims.X <= 0 || dims.Y <= 0 {
			return nil, ErrUnsupportedFile
		}
		res := imageMetadata(format, dims.X, dims.Y)
		heifExtractEXIF(mr, meta, res.Facts)
		return res, nil
	}
	return nil, ErrBudgetExceeded
}

// heifExtractEXIF finds an Exif item via iinf+iloc inside the HEIF meta box
// and runs photoFacts on the bounded TIFF payload without touching image data.
func heifExtractEXIF(mr *MeteredReaderAt, meta []byte, facts map[string]any) {
	if len(meta) < 4 || meta[0] != 0 {
		return
	}
	exifID, ok := heifFindExifItemID(heifChild(meta[4:], "iinf", 0))
	if !ok {
		return
	}
	off, length, ok := heifItemLocation(heifChild(meta[4:], "iloc", 0), exifID)
	if !ok || length < 12 || length > maxImageHeaderBytes || off < 0 || off+length > mr.Size() {
		return
	}
	buf := make([]byte, length)
	if _, err := mr.ReadAt(buf, off); err != nil {
		return
	}
	// ISO/IEC 23008-12 Annex A.2.1: Exif item starts with 4-byte uint32 offset to TIFF header.
	tiffOff := int(binary.BigEndian.Uint32(buf[:4])) + 4
	if tiffOff < 4 || tiffOff+8 > len(buf) {
		return
	}
	photoFacts("tiff", buf[tiffOff:], facts)
}

func heifFindExifItemID(iinf []byte) (uint32, bool) {
	if len(iinf) < 6 {
		return 0, false
	}
	be := binary.BigEndian
	ver := iinf[0]
	var count uint32
	var data []byte
	if ver == 0 {
		count = uint32(be.Uint16(iinf[4:6]))
		data = iinf[6:]
	} else if len(iinf) >= 8 {
		count = be.Uint32(iinf[4:8])
		data = iinf[8:]
	} else {
		return 0, false
	}
	for i := uint32(0); i < min(count, 256) && len(data) >= 8; i++ {
		n := int(be.Uint32(data[:4]))
		if n < 8 || n > len(data) {
			break
		}
		if string(data[4:8]) == "infe" && n >= 16 {
			body := data[8:n]
			infeVer := body[0]
			if infeVer == 2 && len(body) >= 12 && string(body[8:12]) == "Exif" {
				return uint32(be.Uint16(body[4:6])), true
			}
			if infeVer == 3 && len(body) >= 14 && string(body[10:14]) == "Exif" {
				return be.Uint32(body[4:8]), true
			}
		}
		data = data[n:]
	}
	return 0, false
}

func heifItemLocation(iloc []byte, targetID uint32) (int64, int64, bool) {
	if len(iloc) < 8 {
		return 0, 0, false
	}
	be := binary.BigEndian
	ver := iloc[0]
	offSize := int(iloc[4] >> 4)
	lenSize := int(iloc[4] & 0x0f)
	baseOffSize := int(iloc[5] >> 4)
	idxSize := 0
	if ver == 1 || ver == 2 {
		idxSize = int(iloc[5] & 0x0f)
	}
	validSize := func(n int) bool { return n == 0 || n == 4 || n == 8 }
	if !validSize(offSize) || !validSize(lenSize) || !validSize(baseOffSize) || !validSize(idxSize) {
		return 0, 0, false
	}
	readUint := func(b []byte, n int) (uint64, []byte, bool) {
		if len(b) < n {
			return 0, nil, false
		}
		switch n {
		case 0:
			return 0, b, true
		case 4:
			return uint64(be.Uint32(b[:4])), b[4:], true
		case 8:
			return be.Uint64(b[:8]), b[8:], true
		}
		return 0, nil, false
	}
	pos := 6
	var itemCount uint32
	if ver < 2 {
		itemCount = uint32(be.Uint16(iloc[pos : pos+2]))
		pos += 2
	} else {
		if len(iloc) < 10 {
			return 0, 0, false
		}
		itemCount = be.Uint32(iloc[pos : pos+4])
		pos += 4
	}
	data := iloc[pos:]
	for i := uint32(0); i < min(itemCount, 256); i++ {
		var itemID uint32
		if ver < 2 {
			if len(data) < 2 {
				return 0, 0, false
			}
			itemID = uint32(be.Uint16(data[:2]))
			data = data[2:]
		} else {
			if len(data) < 4 {
				return 0, 0, false
			}
			itemID = be.Uint32(data[:4])
			data = data[4:]
		}
		var method uint16
		if ver == 1 || ver == 2 {
			if len(data) < 2 {
				return 0, 0, false
			}
			method = be.Uint16(data[:2]) & 0x0f
			data = data[2:]
		}
		if len(data) < 2 {
			return 0, 0, false
		}
		dataRef := be.Uint16(data[:2])
		data = data[2:]
		baseOff, rest, ok := readUint(data, baseOffSize)
		if !ok || len(rest) < 2 {
			return 0, 0, false
		}
		extCount := int(be.Uint16(rest[:2]))
		data = rest[2:]
		for e := 0; e < extCount; e++ {
			_, data, ok = readUint(data, idxSize)
			if !ok {
				return 0, 0, false
			}
			extOff, rest2, ok := readUint(data, offSize)
			if !ok {
				return 0, 0, false
			}
			extLen, rest3, ok := readUint(rest2, lenSize)
			if !ok {
				return 0, 0, false
			}
			data = rest3
			if itemID == targetID && e == 0 && method == 0 && dataRef == 0 {
				return int64(baseOff + extOff), int64(extLen), true
			}
		}
	}
	return 0, 0, false
}

// The nested boxes all fit in the bounded meta buffer.
func heifChild(data []byte, kind string, index int) []byte {
	for i := 1; len(data) >= 8 && (index == 0 || i <= index); i++ {
		n := int(binary.BigEndian.Uint32(data))
		if n < 8 || n > len(data) {
			return nil
		}
		if (index == 0 || index == i) && string(data[4:8]) == kind {
			return data[8:n]
		}
		data = data[n:]
	}
	return nil
}

func heifPrimaryDimensions(meta []byte) image.Point {
	if len(meta) < 4 || meta[0] != 0 {
		return image.Point{}
	}
	be := binary.BigEndian
	pitm := heifChild(meta[4:], "pitm", 0)
	iprp := heifChild(meta[4:], "iprp", 0)
	ipma := heifChild(iprp, "ipma", 0)
	if len(pitm) < 6 || len(ipma) < 8 || ipma[0] > 1 {
		return image.Point{}
	}
	var primary uint32
	switch {
	case pitm[0] == 0:
		primary = uint32(be.Uint16(pitm[4:]))
	case pitm[0] == 1 && len(pitm) >= 8:
		primary = be.Uint32(pitm[4:])
	default:
		return image.Point{}
	}
	// Version and flags select the widths of item IDs and property indexes.
	itemSize := 2 + int(ipma[0])*2
	propSize := 1 + int(ipma[3]&1)
	data := ipma[8:]
	for range be.Uint32(ipma[4:]) {
		if len(data) < itemSize+1 {
			break
		}
		id := uint32(be.Uint16(data))
		if itemSize == 4 {
			id = be.Uint32(data)
		}
		n := int(data[itemSize]) * propSize
		data = data[itemSize+1:]
		if n > len(data) {
			break
		}
		if id == primary && id != 0 {
			props := heifChild(iprp, "ipco", 0)
			for offset := 0; offset < n; offset += propSize {
				index := int(data[offset] & 0x7f)
				if propSize == 2 {
					index = int(be.Uint16(data[offset:]) & 0x7fff)
				}
				if index == 0 {
					continue
				}
				ispe := heifChild(props, "ispe", index)
				if len(ispe) == 12 && ispe[0] == 0 {
					return image.Pt(int(be.Uint32(ispe[4:])), int(be.Uint32(ispe[8:])))
				}
			}
			break
		}
		data = data[n:]
	}
	return image.Point{}
}
