// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/jpeg"
	"reflect"
	"testing"
)

func testPhotoEXIF(order binary.ByteOrder) []byte {
	// Primary IFD with one nested ExifIFD and deliberately private tags.
	buf := make([]byte, 8+2+6*12+4)
	order.PutUint16(buf, 0x4949)
	if order == binary.BigEndian {
		order.PutUint16(buf, 0x4d4d)
	}
	order.PutUint16(buf[2:], 42)
	order.PutUint32(buf[4:], 8)
	order.PutUint16(buf[8:], 6)
	entry := func(offset int, tag, kind uint16, n, value uint32) {
		order.PutUint16(buf[offset:], tag)
		order.PutUint16(buf[offset+2:], kind)
		order.PutUint32(buf[offset+4:], n)
		order.PutUint32(buf[offset+8:], value)
	}
	text := func(offset int, tag, kind uint16, value string) {
		entry(offset, tag, kind, uint32(len(value)), uint32(len(buf)))
		buf = append(buf, value...)
	}
	entry(10, 0x010f, 2, 4, 0)
	copy(buf[18:], "ABC\x00")
	text(22, 0x0110, 2, "Lens 500\x00")
	entry(34, 0x0112, 3, 1, 0)
	order.PutUint16(buf[42:], 6)
	text(58, 0x8825, 2, "private-gps\x00")
	text(70, 0x9c9b, 1, "B\x00a\x00y\x00\x00\x00")
	offset := len(buf)
	entry(46, 0x8769, 4, 1, uint32(offset))
	buf = append(buf, make([]byte, 2+3*12+4)...)
	order.PutUint16(buf[offset:], 3)
	text(offset+2, 0x9003, 2, "2025:06:19 10:02:33\x00")
	text(offset+14, 0x9286, 2, "private-comment\x00")
	text(offset+26, 0xa431, 2, "private-serial\x00")
	return buf
}

func TestPhotoEXIFAllowlist(t *testing.T) {
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		exif := testPhotoEXIF(order)
		raw := encodedFixture(t, "jpeg", 70, 40)
		header := append([]byte("Exif\x00\x00"), exif...)
		data := binary.BigEndian.AppendUint16([]byte{0xff, 0xd8, 0xff, 0xe1}, uint16(len(header)+2))
		data = append(data, header...)
		data = append(data, raw[2:]...)
		for _, metadataOnly := range []bool{true, false} {
			b := DefaultBudget()
			b.ImageMetadataOnly = metadataOnly
			r := NewMeteredReaderAt(bytes.NewReader(data), int64(len(data)), int64(len(data)))
			result, err := sampleImage(r, "jpg", b)
			if err != nil {
				t.Fatal(err)
			}
			expected := map[string]any{
				"width": 70, "height": 40, "format": "jpeg", "orientation": 6,
				"camera_make": "ABC", "camera_model": "Lens 500", "captured_at": "2025-06-19T10:02:33", "title": "Bay",
			}
			if !reflect.DeepEqual(result.Facts, expected) || result.Text != "" {
				t.Fatalf("unexpected photo facts: %#v", result.Facts)
			}
			if metadataOnly {
				if result.Method != "image_metadata" || len(result.ImageJPEG) != 0 {
					t.Fatal("decoded pixels in metadata mode")
				}
				continue
			}
			cfg, err := jpeg.DecodeConfig(bytes.NewReader(result.ImageJPEG))
			if err != nil || cfg.Width != 40 || cfg.Height != 70 || bytes.Contains(result.ImageJPEG, []byte("private-")) {
				t.Fatal("preview lost orientation or retained private data")
			}
		}
		for i := range len(exif) {
			photoFacts("tiff", exif[:i], map[string]any{})
		}
		order.PutUint32(exif[30:], 0xffffffff)
		order.PutUint32(exif[54:], 8) // a pointer cycle cannot trigger recursion
		facts := map[string]any{}
		photoFacts("tiff", exif, facts)
		if facts["camera_model"] != nil || facts["captured_at"] != nil {
			t.Fatalf("used invalid EXIF offsets: %v", facts)
		}
	}
}

func TestMetadataOnlyLargeImage(t *testing.T) {
	data := encodedFixture(t, "jpeg", 640, 480)
	sof := bytes.Index(data, []byte{0xff, 0xc0})
	binary.BigEndian.PutUint16(data[sof+5:], 50000)
	binary.BigEndian.PutUint16(data[sof+7:], 50000)
	for format, fixture := range map[string][]byte{"jpeg": data, "png": encodedFixture(t, "png", 640, 480), "psd": syntheticPSD(0, 32)} {
		r := NewMeteredReaderAt(bytes.NewReader(fixture), int64(len(fixture)), 1024)
		head := make([]byte, 512)
		if _, err := r.ReadAt(head, 0); err != nil {
			t.Fatal(err)
		}
		got, err := sampleImage(r, format, Budget{ImageMetadataOnly: true}, head)
		if err != nil || got.Method != "image_metadata" || got.Facts["format"] != format || len(got.ImageJPEG) != 0 {
			t.Fatalf("could not index %s in header budget: %v", format, err)
		}
		if format == "jpeg" && got.Facts["width"] != 50000 {
			t.Fatal("lost large photo dimensions")
		}
	}
}

func TestHEIFPrimaryImage(t *testing.T) {
	be := binary.BigEndian
	box := func(kind string, payload []byte) []byte {
		b := be.AppendUint32(nil, uint32(8+len(payload)))
		b = append(b, kind...)
		return append(b, payload...)
	}
	property := func(w, h uint32) []byte {
		return box("ispe", be.AppendUint32(be.AppendUint32(make([]byte, 4), w), h))
	}
	// Property 1 belongs to a thumbnail, property 2 belongs to the primary item.
	ipco := box("ipco", append(property(64, 64), property(4032, 3024)...))
	ipma := box("ipma", []byte{0, 0, 0, 0, 0, 0, 0, 2, 0, 1, 1, 1, 0, 2, 1, 0x82})
	pitm := box("pitm", []byte{0, 0, 0, 0, 0, 2})
	iprp := box("iprp", append(ipco, ipma...))
	meta := box("meta", append(make([]byte, 4), append(pitm, iprp...)...))
	for brand, format := range map[string]string{"heic": "heic", "heix": "heic", "avif": "avif", "mif1": "heif"} {
		src := box("ftyp", []byte(brand+"\x00\x00\x00\x00"))
		src = append(src, box("mdat", make([]byte, 1<<20))...)
		src = append(src, meta...)
		r := NewMeteredReaderAt(bytes.NewReader(src), int64(len(src)), 1024)
		head := make([]byte, 512)
		if _, err := r.ReadAt(head, 0); err != nil {
			t.Fatal(err)
		}
		got, err := sampleImage(r, "", DefaultBudget(), head)
		if err != nil || got.Method != "image_metadata" || got.MimeType != "image/"+format || got.Facts["width"] != 4032 || got.Facts["height"] != 3024 || len(got.ImageJPEG) != 0 {
			t.Fatalf("%s metadata: %+v %v", brand, got, err)
		}
		r = NewMeteredReaderAt(bytes.NewReader(src), int64(len(src)), 64)
		if _, err := sampleHEIF(r, head); !errors.Is(err, ErrBudgetExceeded) {
			t.Fatalf("expected HEIF size limit, got %v", err)
		}
	}
	for i := range len(meta) - 8 {
		if !heifPrimaryDimensions(meta[8 : 8+i]).Eq(image.Point{}) {
			t.Fatal("accepted truncated HEIF properties")
		}
	}
}
