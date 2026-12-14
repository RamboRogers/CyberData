// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"encoding/binary"
	"slices"
)

// compactJPEGHeader skips large XMP, ICC and comment payloads by their
// declared lengths. Both Go decoders consume the same compact header. The
// returned offset is where to resume reading the original file for pixels.
func compactJPEGHeader(mr *MeteredReaderAt, prefix []byte) ([]byte, int64, error) {
	header := []byte{0xff, 0xd8}
	pos := int64(2)
	remaining := maxImageHeaderBytes - len(prefix)
	take := func(n int) error {
		if int64(n) > mr.Size()-pos {
			return ErrMalformedImage
		}
		if pos < int64(len(prefix)) {
			k := min(n, len(prefix)-int(pos))
			header = append(header, prefix[pos:pos+int64(k)]...)
			pos += int64(k)
			n -= k
		}
		if n > remaining {
			return ErrBudgetExceeded
		}
		remaining -= n
		start := len(header)
		header = slices.Grow(header, n)[:start+n]
		_, err := mr.ReadAt(header[start:], pos)
		pos += int64(n)
		return err
	}

	// Bound seeks independently from bytes, even for runs of fill markers.
	var seenEXIF, fill bool
	for range 1024 {
		markerBytes := 2
		if fill {
			markerBytes = 1
		}
		if err := take(markerBytes); err != nil {
			return nil, 0, err
		}
		start := len(header) - 2
		if header[start] != 0xff {
			return nil, 0, ErrMalformedImage
		}
		marker := header[start+1]
		fill = marker == 0xff
		if fill {
			header = header[:start+1]
			continue
		}
		if marker == 0 || marker >= 0xd0 && marker <= 0xd9 {
			return nil, 0, ErrMalformedImage
		}
		if err := take(2); err != nil {
			return nil, 0, err
		}
		n := int(binary.BigEndian.Uint16(header[start+2:])) - 2
		if n < 0 || int64(n) > mr.Size()-pos {
			return nil, 0, ErrMalformedImage
		}
		if marker == 0xda { // Start of scan. Leave entropy data untouched.
			if pos < int64(len(prefix)) {
				header = append(header, prefix[pos:]...)
				pos = int64(len(prefix))
			}
			return header, pos, nil
		}

		keep := n
		switch {
		case marker == 0xe0: // JFIF signature
			keep = min(n, 5)
		case marker == 0xee: // Adobe color transform
			keep = min(n, 12)
		case marker == 0xe1 && !seenEXIF && n >= 6:
			// Keep the first Exif block for allowlisted tags only.
			if err := take(6); err != nil {
				return nil, 0, err
			}
			n -= 6
			if string(header[start+4:]) == "Exif\x00\x00" {
				seenEXIF = true
				keep = n
				break
			}
			fallthrough
		case marker == 0xfe || marker >= 0xe0 && marker <= 0xef:
			header = header[:start]
			pos += int64(n)
			continue
		}
		if keep != n {
			binary.BigEndian.PutUint16(header[start+2:], uint16(keep+2))
		}
		if err := take(keep); err != nil {
			return nil, 0, err
		}
		pos += int64(n - keep)
	}
	return nil, 0, ErrBudgetExceeded
}
