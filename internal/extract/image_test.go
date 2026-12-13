// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"

	"golang.org/x/image/bmp"
)

func encodedFixture(t testing.TB, format string, width, height int) []byte {
	t.Helper()
	src := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			offset := y*src.Stride + 4*x
			pixel := src.Pix[offset : offset+4]
			pixel[0], pixel[1], pixel[2], pixel[3] = byte(x/3), byte(y/3), byte((x+y)/6), 255
		}
	}
	var data bytes.Buffer
	var err error
	if format == "jpeg" {
		err = jpeg.Encode(&data, src, &jpeg.Options{Quality: 89})
	} else {
		err = png.Encode(&data, src)
	}
	if err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func testImageSample(data []byte, limit int64) (*Result, error) {
	return sampleImage(NewMeteredReaderAt(bytes.NewReader(data), int64(len(data)), limit), "jpeg", DefaultBudget())
}

func TestPortableImagePreview(t *testing.T) {
	for _, format := range []string{"jpeg", "png"} {
		data := encodedFixture(t, format, 2048, 1536)
		got, err := testImageSample(data, DefaultMaxSourceBytes)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(got.ImageJPEG))
		if err != nil || cfg.Width != maxPreviewSide || cfg.Height != maxPreviewSide*3/4 || !got.Truncated || got.Facts["width"] != 2048 || got.Facts["format"] != format {
			t.Fatalf("%s: invalid preview %d x %d: %v", format, cfg.Width, cfg.Height, err)
		}
	}
}

func TestTransparentPNGUsesWhitePaper(t *testing.T) {
	page := image.NewNRGBA(image.Rect(0, 0, 48, 24))
	for y := 0; y < 24; y++ {
		for x := 24; x < 48; x++ {
			page.SetNRGBA(x, y, color.NRGBA{A: 128})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, page); err != nil {
		t.Fatal(err)
	}
	got, err := testImageSample(buf.Bytes(), DefaultMaxSourceBytes)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := jpeg.Decode(bytes.NewReader(got.ImageJPEG))
	if err != nil {
		t.Fatal(err)
	}
	left, _, _, _ := preview.At(8, 10).RGBA()
	right, _, _, _ := preview.At(34, 10).RGBA()
	if left>>8 < 245 || right>>8 < 120 || right>>8 > 135 {
		t.Fatalf("alpha compositing: transparent %d, translucent %d", left>>8, right>>8)
	}
}

func TestImageBudgetAndTruncation(t *testing.T) {
	data := encodedFixture(t, "jpeg", 640, 480)
	for _, limit := range []int64{50, int64(len(data) / 2)} {
		if got, err := testImageSample(data, limit); got != nil || !errors.Is(err, ErrBudgetExceeded) {
			t.Fatalf("expected source limit at %d, got preview=%t, error=%v", limit, got != nil, err)
		}
	}
	if got, err := testImageSample(data[:len(data)/2], DefaultMaxSourceBytes); err == nil || got != nil {
		t.Fatalf("truncated image reported success: preview=%t, error=%v", got != nil, err)
	}
}

func BenchmarkImagePreview(b *testing.B) {
	for _, format := range []string{"jpeg", "png"} {
		b.Run(format, func(b *testing.B) {
			data := encodedFixture(b, format, 4032, 3024)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				got, err := testImageSample(data, DefaultMaxSourceBytes)
				if err != nil || len(got.ImageJPEG) == 0 {
					b.Fatalf("%d byte image: %v", len(data), err)
				}
			}
		})
	}
}

func BenchmarkScalePhoto(b *testing.B) {
	src := image.NewYCbCr(image.Rect(0, 0, 4032, 3024), image.YCbCrSubsampleRatio420)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		downscaleImage(src, maxPreviewSide)
	}
}

func TestJPEGOrientationAndMetadata(t *testing.T) {
	data := encodedFixture(t, "jpeg", 70, 40)
	// A single EXIF IFD holding orientation=6 (clockwise), plus a marker
	// that proves the input metadata was stripped during re-encoding.
	exif := []byte("Exif\x00\x00II\x2a\x00\x08\x00\x00\x00\x01\x00\x12\x01\x03\x00\x01\x00\x00\x00\x06\x00\x00\x00\x00\x00\x00\x00private-marker")
	encoded := append([]byte{0xff, 0xd8, 0xff, 0xe1, 0, byte(len(exif) + 2)}, exif...)
	encoded = append(encoded, data[2:]...)
	got, err := testImageSample(encoded, DefaultMaxSourceBytes)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(got.ImageJPEG))
	if err != nil || cfg.Width != 40 || cfg.Height != 70 || bytes.Contains(got.ImageJPEG, []byte("private-marker")) {
		t.Fatalf("oriented, stripped preview: %+v %v", cfg, err)
	}
	for i := range len(encoded) {
		if _, err := jpeg.DecodeConfig(bytes.NewReader(encoded[:i])); err == nil {
			break
		}
		_ = jpegOrientation(encoded[:i])
	}
}

func TestImageOrientationMapping(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 3, 2))
	for i := 0; i < 6; i++ {
		src.SetRGBA(i%3, i/3, color.RGBA{R: byte('a' + i), A: 255})
	}
	for i, want := range []string{"abcdef", "cbafed", "fedcba", "defabc", "adbecf", "daebfc", "fcebda", "cfbead"} {
		preview := orientPreview(src, i+1)
		var got []byte
		for j := 0; j < len(preview.Pix); j += 4 {
			got = append(got, preview.Pix[j])
		}
		if string(got) != want {
			t.Errorf("orientation %d: %q, expected %q", i+1, got, want)
		}
	}
}

func TestImageErrorsAndLimits(t *testing.T) {
	data := encodedFixture(t, "jpeg", 1024, 512)
	if got, err := testImageSample(data[:len(data)/2], DefaultMaxSourceBytes); got != nil || !errors.Is(err, ErrMalformedImage) {
		t.Fatalf("corrupt JPEG %v", err)
	}
	if got, err := testImageSample([]byte("unknown raster codec"), DefaultMaxSourceBytes); got != nil || !errors.Is(err, ErrUnsupportedFile) {
		t.Fatalf("unknown codec %v", err)
	}
	large := bytes.Clone(data)
	sof := bytes.Index(large, []byte{0xff, 0xc0})
	if sof < 0 {
		t.Fatal("fixture missing SOF0")
	}
	binary.BigEndian.PutUint16(large[sof+5:], 50000)
	binary.BigEndian.PutUint16(large[sof+7:], 50000)
	if got, err := testImageSample(large, DefaultMaxSourceBytes); got != nil || !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("oversize JPEG %v", err)
	}

	// A source exactly at the cap must not be charged twice for its header.
	mr := NewMeteredReaderAt(bytes.NewReader(data), int64(len(data)), int64(len(data)))
	sniff := make([]byte, 512)
	if _, err := mr.ReadAt(sniff, 0); err != nil {
		t.Fatal(err)
	}
	got, err := sampleImage(mr, "jpeg", DefaultBudget(), sniff)
	if err != nil || got == nil || len(got.ImageJPEG) == 0 || mr.BytesRead() > int64(len(data)) {
		t.Fatalf("valid input too close to read cap: %v", err)
	}
}

func TestBMPPreview(t *testing.T) {
	var buf bytes.Buffer
	if err := bmp.Encode(&buf, image.NewGray(image.Rect(0, 0, 12, 17))); err != nil {
		t.Fatal(err)
	}
	if got, err := testImageSample(buf.Bytes(), DefaultMaxSourceBytes); err != nil || got.Facts["format"] != "bmp" {
		t.Fatalf("BMP: %v", err)
	}
}

func TestModelPreviewExtremeAspectRatios(t *testing.T) {
	for _, size := range [][2]int{{789, 1}, {1, 1300}, {7, 9}, {80, 400}} {
		w, h := size[0], size[1]
		source := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := range h {
			for x := range w {
				source.Set(x, y, color.Black)
			}
		}
		out, err := encodeImagePreview(source, "gif", 1)
		if err != nil {
			t.Fatal(err)
		}
		img, err := jpeg.Decode(bytes.NewReader(out.ImageJPEG))
		if err != nil {
			t.Fatal(err)
		}
		x, y := img.Bounds().Dx(), img.Bounds().Dy()
		if min(x, y) < 16 || max(x, y) > 16*min(x, y) || max(x, y) > maxPreviewSide {
			t.Fatalf("unsafe model input dimensions %dx%d", x, y)
		}
		if out.Facts["width"] != w || out.Facts["height"] != h {
			t.Fatal("lost original dimensions")
		}
		if w == 789 {
			r, _, _, _ := img.At(x/2, (y-1)/2).RGBA()
			white, _, _, _ := img.At(x/2, 0).RGBA()
			if r > 20000 || white < 50000 {
				t.Fatal("source stretched or lost")
			}
		}
	}
}
