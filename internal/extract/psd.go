// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"encoding/binary"
	"errors"
	"image"
	"io"
)

// Read only the merged image in an 8-bit PSD. Color data, resources and
// layers are length-delimited so even large layer stacks can be skipped.
// https://www.adobe.com/devnet-apps/photoshop/fileformatashtml/
func decodePSD(mr *MeteredReaderAt) (image.Image, error) {
	r := io.NewSectionReader(mr, 0, mr.Size())
	read := func(data []byte) error {
		if _, err := io.ReadFull(r, data); err != nil {
			if errors.Is(err, ErrBudgetExceeded) {
				return ErrBudgetExceeded
			}
			return ErrMalformedImage
		}
		return nil
	}
	var header [26]byte
	if err := read(header[:]); err != nil {
		return nil, err
	}
	be := binary.BigEndian
	if string(header[:4]) != "8BPS" {
		return nil, ErrMalformedImage
	}
	if be.Uint16(header[4:]) != 1 || be.Uint16(header[22:]) != 8 {
		return nil, ErrUnsupportedFile
	}
	channels := int(be.Uint16(header[12:]))
	height, width := int(be.Uint32(header[14:])), int(be.Uint32(header[18:]))
	if channels < 1 || channels > 56 || width < 1 || height < 1 || width > 30000 || height > 30000 {
		return nil, ErrMalformedImage
	}
	if width > maxInputImagePixels/height {
		return nil, ErrBudgetExceeded
	}
	planes := int(be.Uint16(header[24:])) // grayscale (1) or RGB (3)
	if planes != 1 && planes != 3 {
		return nil, ErrUnsupportedFile
	}
	if channels < planes {
		return nil, ErrMalformedImage
	}

	for range 3 {
		if err := read(header[:4]); err != nil {
			return nil, err
		}
		if _, err := r.Seek(int64(be.Uint32(header[:4])), io.SeekCurrent); err != nil {
			return nil, ErrMalformedImage
		}
	}
	if err := read(header[:2]); err != nil {
		return nil, err
	}
	var lengths, packed []byte
	compressedSize := int64(width) * int64(height) * int64(planes)
	switch be.Uint16(header[:2]) {
	case 0: // uncompressed
	case 1: // Each channel has a 16-bit byte count per row, then PackBits data.
		lengths = make([]byte, 2*channels*height)
		if err := read(lengths); err != nil {
			return nil, err
		}
		compressedSize = 0
		for i := range planes * height {
			n := be.Uint16(lengths[i*2:])
			if n == 0 {
				return nil, ErrMalformedImage
			}
			compressedSize += int64(n)
		}
		packed = make([]byte, 65535)
	default:
		return nil, ErrUnsupportedFile
	}

	// Check both physical length and the remaining source budget before
	// allocating a full-size raster, even when a truncated header is valid.
	offset, err := r.Seek(0, io.SeekCurrent)
	if err != nil || compressedSize > mr.Size()-offset {
		return nil, ErrMalformedImage
	}
	if compressedSize > mr.limit-mr.BytesRead() {
		return nil, ErrBudgetExceeded
	}

	img := image.NewRGBA(image.Rect(0, 0, width, height))
	row := make([]byte, width)
	for c := range planes {
		for y := range height {
			if lengths == nil {
				if err := read(row); err != nil {
					return nil, err
				}
			} else {
				src := packed[:be.Uint16(lengths)]
				lengths = lengths[2:]
				if err := read(src); err != nil {
					return nil, err
				}
				if !unpackPSDRow(row, src) {
					return nil, ErrMalformedImage
				}
			}
			line := img.Pix[y*img.Stride : (y+1)*img.Stride]
			for x, value := range row {
				if planes == 1 {
					line[4*x], line[4*x+1], line[4*x+2] = value, value, value
				} else {
					line[4*x+c] = value
				}
				line[4*x+3] = 255
			}
		}
	}
	return img, nil
}

func unpackPSDRow(dst, src []byte) bool {
	for len(src) > 0 {
		op := int(int8(src[0]))
		src = src[1:]
		if op == -128 {
			continue
		}
		n := 1 + max(op, -op)
		if n > len(dst) {
			return false
		}
		if op >= 0 {
			if n > len(src) {
				return false
			}
			copy(dst[:n], src[:n])
			src = src[n:]
		} else {
			if len(src) == 0 {
				return false
			}
			for i := range n {
				dst[i] = src[0]
			}
			src = src[1:]
		}
		dst = dst[n:]
	}
	return len(dst) == 0
}
