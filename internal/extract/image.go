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

	"github.com/RamboRogers/cyberdata/v2/internal/store"
	"golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	"golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

const (
	maxInputImagePixels = 40_000_000
	maxPreviewSide      = 1024
	maxImageHeaderBytes = 256 << 10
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

func imageMetadata(format string, width, height int) *Result {
	mime := "image/" + format
	if format == "psd" {
		mime = "image/vnd.adobe.photoshop"
	}
	return headerFacts("image_metadata", mime, map[string]any{"width": width, "height": height, "format": format})
}

func sampleImage(mr *MeteredReaderAt, ext string, b Budget, sniff ...[]byte) (*Result, error) {
	var prefix []byte
	if len(sniff) > 0 {
		prefix = sniff[0]
	}
	if isHEIF(prefix) {
		return sampleHEIF(mr, prefix)
	}
	if bytes.HasPrefix(prefix, []byte("8BPS")) || (ext == "psd" && len(sniff) == 0) {
		if b.ImageMetadataOnly {
			head, _, err := otherPrefix(mr, prefix, 26)
			if err != nil {
				return nil, err
			}
			be := binary.BigEndian
			if len(head) < 26 || string(head[:4]) != "8BPS" || be.Uint16(head[4:]) != 1 {
				return nil, ErrUnsupportedFile
			}
			w, h := int(be.Uint32(head[18:])), int(be.Uint32(head[14:]))
			if min(w, h) < 1 || max(w, h) > 30000 {
				return nil, ErrMalformedImage
			}
			return imageMetadata("psd", w, h), nil
		}
		img, err := decodePSD(mr)
		if err != nil {
			return nil, err
		}
		return encodeImagePreview(img, "psd", 1)
	}
	if len(sniff) == 0 {
		// Nested previews can arrive without a format probe.
		var err error
		prefix, _, err = otherPrefix(mr, nil, 2)
		if err != nil {
			return nil, imageDecodeError(mr, err)
		}
	}
	offset := int64(len(prefix))
	if bytes.HasPrefix(prefix, []byte{0xff, 0xd8}) {
		var err error
		prefix, offset, err = compactJPEGHeader(mr, prefix)
		if err != nil {
			return nil, imageDecodeError(mr, err)
		}
	}
	// Reuse the sniffed bytes and configuration header for decoding. Limit
	// the cache independently of how much metadata the input claims to have.
	var header bytes.Buffer
	header.Write(prefix)
	body := io.NewSectionReader(mr, offset, mr.Size()-offset)
	cfgReader := io.MultiReader(bytes.NewReader(header.Bytes()), io.TeeReader(io.LimitReader(body, maxImageHeaderBytes), &header), body)
	if b.ImageMetadataOnly {
		cfgReader = io.LimitReader(cfgReader, maxImageHeaderBytes)
	}
	cfg, format, err := image.DecodeConfig(cfgReader)
	if err != nil {
		if b.ImageMetadataOnly && header.Len() >= maxImageHeaderBytes && mr.Size() > maxImageHeaderBytes {
			return nil, ErrBudgetExceeded
		}
		return nil, imageDecodeError(mr, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, ErrMalformedImage
	}
	metadata := imageMetadata(format, cfg.Width, cfg.Height)
	orientation := photoFacts(format, header.Bytes(), metadata.Facts)
	if format == "webp" && metadata.Facts["camera_make"] == nil && metadata.Facts["captured_at"] == nil && metadata.Facts["title"] == nil {
		if exif := webpEXIFAt(mr); len(exif) > 0 {
			if o := photoFacts("tiff", exif, metadata.Facts); o > 1 {
				orientation = o
			}
		}
	}
	if b.ImageMetadataOnly {
		return metadata, nil
	}
	if cfg.Width > maxInputImagePixels/cfg.Height {
		return nil, ErrBudgetExceeded
	}
	n := offset + int64(header.Len()-len(prefix))
	reader := io.MultiReader(bytes.NewReader(header.Bytes()), io.NewSectionReader(mr, n, mr.Size()-n))
	img, decoded, err := image.Decode(reader)
	if err != nil {
		return nil, imageDecodeError(mr, err)
	}
	if decoded != format || img.Bounds().Dx() > cfg.Width || img.Bounds().Dy() > cfg.Height {
		return nil, ErrMalformedImage
	}

	return metadata.withPreview(img, orientation)
}

func encodeImagePreview(img image.Image, format string, orientation int) (*Result, error) {
	return imageMetadata(format, img.Bounds().Dx(), img.Bounds().Dy()).withPreview(img, orientation)
}

func (r *Result) withPreview(img image.Image, orientation int) (*Result, error) {
	dst := orientPreview(downscaleImage(img, maxPreviewSide), orientation)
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
		r.Facts["preview_padded"] = true
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 80}); err != nil {
		return nil, err
	}
	r.Method = "image_preview"
	r.ImageJPEG = out.Bytes()
	r.Ranges = []store.SampleRange{{Kind: "image"}}
	r.Truncated = max(img.Bounds().Dx(), img.Bounds().Dy()) > maxPreviewSide
	return r, nil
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
