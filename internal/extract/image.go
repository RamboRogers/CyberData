// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"

	"github.com/RamboRogers/cyberdata/internal/store"
	"golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	"golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

const (
	maxInputImagePixels = 40_000_000
	maxPreviewSide      = 1024
)

var ErrMalformedImage = errors.New("malformed image")

func imageDecodeError(mr *MeteredReaderAt, err error) error {
	// Some image decoders turn a short read into a generic format error.
	if errors.Is(err, ErrBudgetExceeded) || (mr.BytesRead() >= mr.limit && mr.Size() > mr.limit) {
		return ErrBudgetExceeded
	}
	switch err.(type) {
	case jpeg.UnsupportedError, png.UnsupportedError, tiff.UnsupportedError:
		return ErrUnsupportedFile
	}
	if errors.Is(err, image.ErrFormat) || errors.Is(err, bmp.ErrUnsupported) {
		return ErrUnsupportedFile
	}
	return fmt.Errorf("%w: %w", ErrMalformedImage, err)
}

func sampleImage(mr *MeteredReaderAt, ext string, _ Budget, sniff ...[]byte) (*Result, error) {
	if (len(sniff) > 0 && bytes.HasPrefix(sniff[0], []byte("8BPS"))) || (ext == "psd" && len(sniff) == 0) {
		img, err := decodePSD(mr)
		if err != nil {
			return nil, err
		}
		return encodeImagePreview(img, "psd", 1)
	}
	// Reuse the sniffed bytes and configuration header for decoding. Limit
	// the cache independently of how much metadata the input claims to have.
	var header bytes.Buffer
	if len(sniff) > 0 {
		header.Write(sniff[0])
	}
	body := io.NewSectionReader(mr, int64(header.Len()), mr.Size()-int64(header.Len()))
	cfgReader := io.MultiReader(bytes.NewReader(header.Bytes()), io.TeeReader(io.LimitReader(body, 256<<10), &header), body)
	cfg, format, err := image.DecodeConfig(cfgReader)
	if err != nil {
		return nil, imageDecodeError(mr, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, ErrMalformedImage
	}
	if cfg.Width > maxInputImagePixels/cfg.Height {
		return nil, ErrBudgetExceeded
	}
	n := int64(header.Len())
	reader := io.MultiReader(bytes.NewReader(header.Bytes()), io.NewSectionReader(mr, n, mr.Size()-n))
	img, decoded, err := image.Decode(reader)
	if err != nil {
		return nil, imageDecodeError(mr, err)
	}
	if decoded != format || img.Bounds().Dx() > cfg.Width || img.Bounds().Dy() > cfg.Height {
		return nil, ErrMalformedImage
	}

	orientation := 1
	if format == "jpeg" {
		orientation = jpegOrientation(header.Bytes())
	}
	return encodeImagePreview(img, format, orientation)
}

func encodeImagePreview(img image.Image, format string, orientation int) (*Result, error) {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	dst := orientPreview(downscaleImage(img, maxPreviewSide), orientation)
	facts := map[string]any{"width": w, "height": h, "format": format}
	// Vision encoders can reject extreme aspect ratios and sub-patch
	// dimensions. Center the original pixels on white, without stretching.
	pw, ph := dst.Bounds().Dx(), dst.Bounds().Dy()
	if min(pw, ph) < 16 || max(pw, ph) > 16*min(pw, ph) {
		width, height := max(64, pw), max(64, ph)
		canvas := image.NewRGBA(image.Rect(0, 0, width, height))
		draw.Draw(canvas, canvas.Bounds(), image.White, image.Point{}, draw.Src)
		rect := image.Rect(0, 0, pw, ph).Add(image.Pt((width-pw)/2, (height-ph)/2))
		draw.Draw(canvas, rect, dst, dst.Bounds().Min, draw.Src)
		dst = canvas
		facts["preview_padded"] = true
	}
	mime := "image/" + format
	if format == "psd" {
		mime = "image/vnd.adobe.photoshop"
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 80}); err != nil {
		return nil, err
	}
	return &Result{
		Method:    "image_preview",
		ImageJPEG: out.Bytes(),
		Ranges:    []store.SampleRange{{Kind: "image"}},
		Truncated: w > maxPreviewSide || h > maxPreviewSide,
		Facts:     facts,
		MimeType:  mime,
	}, nil
}

func downscaleImage(src image.Image, maxSide int) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if side := max(w, h); side > maxSide {
		w, h = max(1, w*maxSide/side), max(1, h*maxSide/side)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	// JPEG cannot represent alpha. Use a white backing so scans and
	// transparent documents keep their dark text legible.
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	// Unlike the full tent kernel, this uses four samples per output pixel
	// without a float buffer proportional to the original image height.
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
	return dst
}

// Read only the EXIF orientation field in JPEG APP1. Ignore broken or
// absent metadata. The freshly encoded preview carries no EXIF payload.
func jpegOrientation(data []byte) int {
	if len(data) < 2 || data[0] != 0xff || data[1] != 0xd8 {
		return 1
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
			return tiffOrientation(segment[6:])
		}
		data = data[n+2:]
	}
	return 1
}

func tiffOrientation(data []byte) int {
	if len(data) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(data[:4]) {
	case "II\x2a\x00":
		order = binary.LittleEndian
	case "MM\x00\x2a":
		order = binary.BigEndian
	default:
		return 1
	}
	offset := int(order.Uint32(data[4:]))
	if offset < 8 || offset > len(data)-2 {
		return 1
	}
	count := int(order.Uint16(data[offset:]))
	data = data[offset+2:]
	for ; count > 0 && len(data) >= 12; count-- {
		if order.Uint16(data) == 0x112 && order.Uint16(data[2:]) == 3 && order.Uint32(data[4:]) == 1 {
			return int(order.Uint16(data[8:]))
		}
		data = data[12:]
	}
	return 1
}

func orientPreview(img *image.RGBA, orientation int) *image.RGBA {
	if orientation < 2 || orientation > 8 {
		return img
	}
	w, h := img.Rect.Dx(), img.Rect.Dy()
	if orientation >= 5 {
		w, h = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < img.Rect.Dy(); y++ {
		for x := 0; x < img.Rect.Dx(); x++ {
			u, v := x, y
			if orientation >= 5 {
				u, v = v, u
			}
			if orientation == 2 || orientation == 3 || orientation == 6 || orientation == 7 {
				u = w - 1 - u
			}
			if orientation == 3 || orientation == 4 || orientation == 7 || orientation == 8 {
				v = h - 1 - v
			}
			dst.SetRGBA(u, v, img.RGBAAt(x, y))
		}
	}
	return dst
}
