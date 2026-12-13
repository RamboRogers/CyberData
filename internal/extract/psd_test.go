// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

func syntheticPSD(compression uint16, size int) []byte {
	data := make([]byte, 40)
	copy(data, "8BPS")
	be := binary.BigEndian
	be.PutUint16(data[4:], 1)
	be.PutUint16(data[12:], 3)
	be.PutUint32(data[14:], uint32(size))
	be.PutUint32(data[18:], uint32(size))
	be.PutUint16(data[22:], 8)
	be.PutUint16(data[24:], 3)
	be.PutUint16(data[38:], compression)
	if compression == 1 {
		for range 3 * size {
			data = append(data, 0, 2)
		}
	}
	for _, v := range []byte{210, 60, 35} {
		for range size {
			if compression == 1 {
				data = append(data, byte(1-size), v)
			} else {
				data = append(data, bytes.Repeat([]byte{v}, size)...)
			}
		}
	}
	return data
}

func TestPSDComposite(t *testing.T) {
	for _, compression := range []uint16{0, 1} {
		data := syntheticPSD(compression, 32)
		sample, err := sampleImage(NewMeteredReaderAt(bytes.NewReader(data), int64(len(data)), DefaultMaxSourceBytes), "psd", DefaultBudget())
		if err != nil || sample.MimeType != "image/vnd.adobe.photoshop" {
			t.Fatalf("compression %d: %v", compression, err)
		}
		img, err := jpeg.Decode(bytes.NewReader(sample.ImageJPEG))
		if err != nil || img.Bounds().Dx() != 32 || img.Bounds().Dy() != 32 {
			t.Fatalf("preview decode %v", err)
		}
		pixel := color.RGBAModel.Convert(img.At(12, 7)).(color.RGBA)
		if pixel.R < 200 || pixel.G > 65 || pixel.B > 45 {
			t.Fatalf("wrong channels: %+v", pixel)
		}
	}
}

func TestPSDReaderLimits(t *testing.T) {
	data := syntheticPSD(1, 16)
	for _, tc := range []struct {
		data  []byte
		limit int64
		want  error
	}{
		{data, 52, ErrBudgetExceeded},
		{data[:len(data)-2], DefaultMaxSourceBytes, ErrMalformedImage},
		{syntheticPSD(3, 32), DefaultMaxSourceBytes, ErrUnsupportedFile},
	} {
		if _, err := decodePSD(NewMeteredReaderAt(bytes.NewReader(tc.data), int64(len(tc.data)), tc.limit)); !errors.Is(err, tc.want) {
			t.Fatalf("decode error %v want %v", err, tc.want)
		}
	}
	row := make([]byte, 4)
	if !unpackPSDRow(row, []byte{128, 1, 12, 15, 255, 33}) || !bytes.Equal(row, []byte{12, 15, 33, 33}) {
		t.Errorf("bad literals and runs: %v", row)
	}
	for _, src := range [][]byte{{3, 1}, {254}, {248, 0}, {128}, {0, 9}} {
		if unpackPSDRow(row, src) {
			t.Errorf("accepted malformed PackBits: %v", src)
		}
	}
}

func TestPSDGrayscaleSkipsLayers(t *testing.T) {
	data := syntheticPSD(0, 32)
	binary.BigEndian.PutUint16(data[12:], 1)
	binary.BigEndian.PutUint16(data[24:], 1)
	data = data[:40+32*32]
	binary.BigEndian.PutUint32(data[34:], 65536)
	withLayers := append(bytes.Clone(data[:38]), make([]byte, 65536)...)
	withLayers = append(withLayers, data[38:]...)
	mr := NewMeteredReaderAt(bytes.NewReader(withLayers), int64(len(withLayers)), 2048)
	img, err := decodePSD(mr)
	if err != nil {
		t.Fatal(err)
	}
	pixel := color.RGBAModel.Convert(img.At(4, 8)).(color.RGBA)
	if pixel != (color.RGBA{210, 210, 210, 255}) || mr.BytesRead() != int64(len(data)) {
		t.Fatalf("grayscale preview %v, source bytes %d", pixel, mr.BytesRead())
	}
}

func TestPSDPreviewThroughSampleFile(t *testing.T) {
	const width, height = 541, 493
	data := syntheticPSD(1, 2)[:40]
	binary.BigEndian.PutUint32(data[14:], height)
	binary.BigEndian.PutUint32(data[18:], width)
	// Each channel has four 128-byte runs followed by a final 29-byte run.
	for range 3 * height {
		data = append(data, 0, 10)
	}
	for _, v := range []byte{24, 122, 210} {
		for range height {
			data = append(data, 129, v, 129, v, 129, v, 129, v, 228, v)
		}
	}
	f, err := os.Create(filepath.Join(t.TempDir(), "composite.psd"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		t.Fatal(err)
	}
	result, err := SampleFile(f, int64(len(data)), f.Name(), DefaultBudget())
	if err != nil {
		t.Fatal(err)
	}
	preview, err := jpeg.DecodeConfig(bytes.NewReader(result.ImageJPEG))
	if err != nil || preview.Width != width || preview.Height != height || result.Facts["format"] != "psd" {
		t.Fatalf("preview %+v: %v", preview, err)
	}
}
