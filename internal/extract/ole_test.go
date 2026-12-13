// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"unicode/utf16"
)

func oleText(s string) []byte {
	var out []byte
	for _, v := range utf16.Encode([]rune(s)) {
		out = binary.LittleEndian.AppendUint16(out, v)
	}
	return out
}

// Synthetic CFB v3 with one directory, one FAT, a mini stream and one
// conventional stream. No private or third-party documents are needed.
func oleFixture(name string, payload []byte, current []byte) []byte {
	data := make([]byte, 13*512)
	bin := binary.LittleEndian
	copy(data, []byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1})
	bin.PutUint16(data[26:], 3)
	bin.PutUint16(data[28:], 0xfffe)
	bin.PutUint16(data[30:], 9)
	bin.PutUint16(data[32:], 6)
	bin.PutUint32(data[44:], 1)
	bin.PutUint32(data[48:], 1)
	bin.PutUint32(data[56:], 4096)
	bin.PutUint32(data[60:], 2)
	bin.PutUint32(data[64:], 1)
	bin.PutUint32(data[68:], oleEnd)
	for i := 80; i < 512; i++ {
		data[i] = 0xff
	}
	fat := data[512:1024]
	for i := range fat {
		fat[i] = 0xff
	}
	bin.PutUint32(fat, 0xfffffffd)
	for i := 1; i <= 3; i++ {
		bin.PutUint32(fat[i*4:], oleEnd)
	}
	for i := 4; i < 11; i++ {
		bin.PutUint32(fat[i*4:], uint32(i+1))
	}
	bin.PutUint32(fat[44:], oleEnd)
	dir := data[1024:1536]
	record := func(id int, name string, first, size uint32) {
		d := dir[id*128:]
		copy(d, oleText(name))
		bin.PutUint16(d[64:], uint16(len(oleText(name))+2))
		d[66] = 2
		for i := 68; i < 80; i++ {
			d[i] = 0xff
		}
		bin.PutUint32(d[116:], first)
		bin.PutUint32(d[120:], size)
	}
	record(0, "Root Entry", 3, 512)
	dir[66] = 5
	bin.PutUint32(dir[76:], 1)
	record(1, name, 4, 4096)
	if current != nil {
		bin.PutUint32(dir[128+72:], 2)
		record(2, "Current User", 0, uint32(len(current)))
		bin.PutUint32(data[1536:], oleEnd)
		copy(data[2048:], current)
	}
	copy(data[5*512:], payload)
	return data
}

func oleReader(data []byte) *MeteredReaderAt {
	return NewMeteredReaderAt(bytes.NewReader(data), int64(len(data)), DefaultMaxSourceBytes)
}

func biffRecord(kind uint16, body ...byte) []byte {
	h := binary.LittleEndian.AppendUint16(nil, kind)
	h = binary.LittleEndian.AppendUint16(h, uint16(len(body)))
	return append(h, body...)
}

func TestOLEWorkbook(t *testing.T) {
	data := biffRecord(0x809, 0, 6, 5, 0)
	body := append([]byte{1, 0, 0, 0, 1, 0, 0, 0, 5, 0, 1}, oleText("Caféβ")...)
	data = append(data, biffRecord(0xfc, body...)...)
	header := biffRecord(0x85, 0, 0, 0, 0, 0, 0, 4, 0, 'W', 'o', 'r', 'k')
	binary.LittleEndian.PutUint32(header[4:], uint32(len(data)+len(header)+4))
	data = append(data, header...)
	data = append(data, biffRecord(0xa)...)
	data = append(data, biffRecord(0x809, 0, 6, 0x10, 0)...)
	data = append(data, biffRecord(0xfd, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0)...)
	data = append(data, biffRecord(0x27e, 1, 0, 1, 0, 0, 0, 170, 0, 0, 0)...)
	data = append(data, biffRecord(0xa)...)
	buf := oleFixture("Workbook", data, nil)
	out, err := sampleOLE(oleReader(buf), "xls", DefaultBudget())
	if err != nil || out.Method != "xls_cells" || out.Text != "R2C1 Caféβ\nR2C2 42" || out.Ranges[0].Sheet != "Work" || out.Ranges[0].Start != 2 || out.Ranges[0].End != 2 {
		t.Fatalf("workbook: %+v %v", out, err)
	}
}

func pptRecord(kind uint16, version byte, body []byte) []byte {
	b := binary.LittleEndian.AppendUint16([]byte{version, 0}, kind)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(body)))
	return append(b, body...)
}

func TestOLEPresentation(t *testing.T) {
	user := pptRecord(0xff6, 0, make([]byte, 20))
	binary.LittleEndian.PutUint32(user[12:], 0xe391c05f)
	content := pptRecord(0xfa0, 0, oleText("Café monsoon"))
	content = append(content, pptRecord(0xfa8, 0, []byte("First region"))...)
	hidden := pptRecord(0xfee, 0, []byte("Unrelated binary storage"))
	content = append(content, hidden...)
	raw := oleFixture("PowerPoint Document", pptRecord(0x3ee, 15, pptRecord(0xf00d, 0, content)), user)
	out, err := sampleOLE(oleReader(raw), "ppt", DefaultBudget())
	if err != nil || out.Method != "ppt_text" || out.Text != "Café monsoon\n\nFirst region" || out.Ranges[0].End != 2 {
		t.Fatalf("powerpoint %+v %v", out, err)
	}
}

func TestOLEEncryptionAndMalformedContainers(t *testing.T) {
	user := pptRecord(0xff6, 0, make([]byte, 20))
	binary.LittleEndian.PutUint32(user[12:], 0xf3d1c4df)
	filepass := append(biffRecord(0x809, 0, 6, 5, 0), biffRecord(0x2f, 1, 0)...)
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"encrypted container", oleFixture("EncryptedPackage", nil, nil)},
		{"encryption descriptor", oleFixture("EncryptionInfo", nil, nil)},
		{"BIFF FilePass", oleFixture("Book", filepass, nil)},
		{"encrypted powerpoint", oleFixture("PowerPoint Document", pptRecord(0xfa8, 0, []byte("Never read this text")), user)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := sampleOLE(oleReader(tc.data), "pptx", DefaultBudget())
			if out != nil || !errors.Is(err, ErrEncryptedFile) {
				t.Fatal("encrypted content was not rejected", err)
			}
		})
	}
	word := make([]byte, 12)
	word[11] = 1
	if err := checkOLEEncryption(oleReader(oleFixture("WordDocument", word, nil))); !errors.Is(err, ErrEncryptedFile) {
		t.Fatal(err)
	}
	buf := oleFixture("Workbook", nil, nil)
	if _, err := sampleOLE(NewMeteredReaderAt(bytes.NewReader(buf), int64(len(buf)), 1024), "xls", DefaultBudget()); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatal("read budget", err)
	}
	for _, off := range []int{512 + 4, 1024 + 128 + 72, 512 + 16} {
		malformed := bytes.Clone(buf)
		binary.LittleEndian.PutUint32(malformed[off:], 1)
		if off == 512+16 {
			binary.LittleEndian.PutUint32(malformed[off:], 4)
		}
		if out, err := sampleOLE(oleReader(malformed), "xls", DefaultBudget()); err == nil || out != nil {
			t.Fatal("accepted a cyclic directory or data chain", off)
		}
	}
	fp := pptRecord(0xfa8, 0, []byte("A"))
	for range 35 {
		fp = pptRecord(0x3ee, 15, fp)
	}
	if _, err := sampleOLE(oleReader(oleFixture("PowerPoint Document", fp, nil)), "ppt", DefaultBudget()); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatal("deep container", err)
	}
	if out, err := sampleOLE(oleReader(oleFixture("Workbook", []byte(strings.Repeat("No usable BIFF data", 5)), nil)), "xls", DefaultBudget()); out != nil || err == nil {
		t.Fatal("garbage was indexed")
	}
}
