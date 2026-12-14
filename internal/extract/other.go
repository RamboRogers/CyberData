// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"path"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/RamboRogers/cyberdata/v2/internal/policy"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func isExpandedMediaSignature(ext string, sniff []byte) bool {
	if len(sniff) < 4 {
		return false
	}
	switch {
	case bytes.HasPrefix(sniff, []byte("fLaC")):
		return true
	case bytes.HasPrefix(sniff, []byte("OggS")):
		return true
	case len(sniff) >= 12 && (string(sniff[:4]) == "RIFF" || string(sniff[:4]) == "RF64") &&
		(string(sniff[8:12]) == "WAVE" || string(sniff[8:12]) == "AVI "):
		return true
	case len(sniff) >= 12 && string(sniff[:4]) == "FORM" && (string(sniff[8:12]) == "AIFF" || string(sniff[8:12]) == "AIFC"):
		return true
	case len(sniff) >= 16 && bytes.Equal(sniff[:16], asfHeaderGUID):
		return true
	case string(sniff[:4]) == "caff":
		return true
	case string(sniff[:4]) == "wvpk" || string(sniff[:4]) == "MAC " || string(sniff[:4]) == "DSD ":
		return true
	case len(sniff) >= 16 && string(sniff[:4]) == "FRM8" && string(sniff[12:16]) == "DSD ":
		return true
	case string(sniff[:4]) == "MPCK" || string(sniff[:3]) == "MP+":
		return true
	case len(sniff) >= 13 && string(sniff[:3]) == "FLV" && sniff[3] == 1:
		return true
	case bytes.HasPrefix(sniff, []byte{0x00, 0x00, 0x01, 0xba}):
		return true
	case isMP3Signature(ext, sniff):
		return true
	}
	stride, _ := mpegTSPacketLayout(sniff)
	return stride > 0
}

func preferOther(ext string, sniff []byte) bool {
	return ext == "drawio" || ext == "svg" || ext == "thmx" ||
		bytes.HasPrefix(sniff, []byte("PK\x03\x04")) || bytes.HasPrefix(sniff, []byte("PK\x05\x06")) ||
		bytes.HasPrefix(sniff, []byte("7z\xbc\xaf\x27\x1c")) ||
		bytes.HasPrefix(sniff, []byte("\xff\xfe")) || bytes.HasPrefix(sniff, []byte("\xfe\xff"))
}

// Do not treat runs of arbitrary binary bytes as human prose. A recognized
// container can still yield useful, explicitly labeled structural facts.
func sampleOther(mr *MeteredReaderAt, ext string, sniff []byte, _ Budget) (*Result, error) {
	switch {
	case len(sniff) == 0:
		return nil, ErrUnsupportedFile
	case bytes.HasPrefix(sniff, []byte("7z\xbc\xaf\x27\x1c")):
		return sample7zHeader(mr, sniff)
	case bytes.HasPrefix(sniff, []byte("PK\x03\x04")), bytes.HasPrefix(sniff, []byte("PK\x05\x06")):
		if ext == "thmx" {
			return sampleTheme(mr)
		}
		return sampleZIPDirectory(mr)
	case movieSignature(ext, sniff):
		return sampleMP4(mr)
	case bytes.HasPrefix(sniff, []byte("\x1a\x45\xdf\xa3")):
		return sampleMatroska(mr)
	case bytes.HasPrefix(sniff, []byte("fLaC")):
		return sampleFLAC(mr, sniff)
	case bytes.HasPrefix(sniff, []byte("OggS")):
		return sampleOgg(mr)
	case len(sniff) >= 12 && (string(sniff[:4]) == "RIFF" || string(sniff[:4]) == "RF64") &&
		(string(sniff[8:12]) == "WAVE" || string(sniff[8:12]) == "AVI "):
		return sampleRIFF(mr, sniff)
	case len(sniff) >= 12 && string(sniff[:4]) == "FORM" && (string(sniff[8:12]) == "AIFF" || string(sniff[8:12]) == "AIFC"):
		return sampleAIFF(mr, sniff)
	case len(sniff) >= 16 && bytes.Equal(sniff[:16], asfHeaderGUID):
		return sampleASF(mr, sniff)
	case len(sniff) >= 4 && string(sniff[:4]) == "caff":
		return sampleCAF(mr, sniff)
	case len(sniff) >= 4 && string(sniff[:4]) == "wvpk":
		return sampleWavPack(mr, sniff)
	case len(sniff) >= 4 && string(sniff[:4]) == "MAC ":
		return sampleAPE(mr, sniff)
	case len(sniff) >= 4 && string(sniff[:4]) == "DSD ":
		return sampleDSF(mr, sniff)
	case len(sniff) >= 16 && string(sniff[:4]) == "FRM8" && string(sniff[12:16]) == "DSD ":
		return sampleDFF(mr, sniff)
	case len(sniff) >= 4 && (string(sniff[:4]) == "MPCK" || string(sniff[:3]) == "MP+"):
		return sampleMusepack(mr, sniff)
	case len(sniff) >= 13 && string(sniff[:3]) == "FLV" && sniff[3] == 1:
		return sampleFLV(mr, sniff)
	case bytes.HasPrefix(sniff, []byte{0x00, 0x00, 0x01, 0xba}):
		return sampleMPEGPS(mr, sniff)
	case isMP3Signature(ext, sniff):
		return sampleMP3(mr, sniff)
	case func() bool { s, _ := mpegTSPacketLayout(sniff); return s > 0 }():
		return sampleMPEGTS(mr, sniff)
	case ext == "svg":
		return sampleSVG(mr, sniff)
	case ext == "drawio":
		return sampleDrawIO(mr, sniff)
	case bytes.HasPrefix(sniff, []byte("\xff\xfe")), bytes.HasPrefix(sniff, []byte("\xfe\xff")):
		return sampleUTF16(mr, sniff)
	case bytes.HasPrefix(sniff, []byte("SQLite format 3\x00")) && len(sniff) >= 100:
		size := int(binary.BigEndian.Uint16(sniff[16:]))
		if size == 1 {
			size = 65536
		}
		if size >= 512 && size <= 65536 && size&(size-1) == 0 {
			return headerFacts("sqlite_header", "application/vnd.sqlite3", map[string]any{
				"format": "SQLite 3", "database_page_size": size, "database_page_count": binary.BigEndian.Uint32(sniff[28:]),
			}), nil
		}
	case len(sniff) >= 8 && (string(sniff[:3]) == "FWS" || string(sniff[:3]) == "CWS" || string(sniff[:3]) == "ZWS"):
		// Never decompress or execute SWF bytecode.
		return headerFacts("swf_header", "application/x-shockwave-flash", map[string]any{
			"format": "SWF", "version": sniff[3], "declared_size": binary.LittleEndian.Uint32(sniff[4:]),
		}), nil
	}
	return nil, ErrUnsupportedFile
}

func headerFacts(method, mime string, facts map[string]any) *Result {
	return &Result{
		Method: method, MimeType: mime, Facts: facts, Truncated: true,
		Ranges: []store.SampleRange{{Kind: "header", Start: 1, End: 1}},
	}
}

// Reuse the initial format probe. This also permits a complete small file
// that fits the byte limit exactly, without rereading its first 512 bytes.
func otherPrefix(mr *MeteredReaderAt, sniff []byte, limit int64) ([]byte, bool, error) {
	end := min(mr.Size(), limit)
	if end <= int64(len(sniff)) {
		return sniff[:end], end < mr.Size(), nil
	}
	buf := make([]byte, end)
	copy(buf, sniff)
	if _, err := mr.ReadAt(buf[len(sniff):], int64(len(sniff))); err != nil {
		return nil, false, err
	}
	return buf, end < mr.Size(), nil
}

func sampleUTF16(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	buf, cut, err := otherPrefix(mr, sniff, 64<<10)
	if err != nil {
		return nil, err
	}
	if len(buf) < 4 || len(buf)%2 != 0 {
		return nil, ErrUnsupportedFile
	}
	var order binary.ByteOrder = binary.LittleEndian
	if buf[0] == 0xfe {
		order = binary.BigEndian
	}
	units := make([]uint16, (len(buf)-2)/2)
	for i := range units {
		units[i] = order.Uint16(buf[2+i*2:])
	}
	text := strings.TrimSpace(string(utf16.Decode(units)))
	if text == "" || !looksLikeText([]byte(text)) || strings.ContainsRune(text, utf8.RuneError) {
		return nil, ErrUnsupportedFile
	}
	return &Result{
		Method: "utf16_text", MimeType: "text/plain; charset=utf-16", Text: text, Truncated: cut,
		Ranges: []store.SampleRange{{Kind: "lines", Start: 1, End: 1 + strings.Count(text, "\n")}},
	}, nil
}

// Inspect only the central directory. No entry body is opened or decompressed.
// Do not publish a partial list before checking every entry for encryption.
func sampleZIPDirectory(mr *MeteredReaderAt) (*Result, error) {
	zr, err := zip.NewReader(mr, mr.Size())
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		if errors.Is(err, ErrBudgetExceeded) || mr.BytesRead() >= mr.limit {
			return nil, ErrBudgetExceeded
		}
		return nil, ErrUnsupportedFile
	}
	if len(zr.File) > maxZIPMembers {
		return nil, ErrBudgetExceeded
	}
	var names []string
	total := 0
	for _, f := range zr.File {
		if f.Flags&0x41 != 0 || f.Method == 99 {
			return nil, ErrEncryptedFile
		}
		if !f.Mode().IsRegular() || f.UncompressedSize64 == 0 || !safeMemberName(f.Name) {
			continue
		}
		total++
		if len(names) < 96 {
			names = append(names, f.Name)
		}
	}
	r := headerFacts("zip_directory", "application/zip", map[string]any{"format": "ZIP", "visible_files": total})
	if len(names) > 0 {
		r.Text = strings.Join(names, "\n")
		r.Ranges = []store.SampleRange{{Kind: "member names", Start: 1, End: len(names), Total: total}}
		r.Truncated = len(names) < total
	}
	return r, nil
}

func safeMemberName(name string) bool {
	if len(name) > 512 || !utf8.ValidString(name) || strings.ContainsAny(name, ":\\") ||
		policy.ValidateRelativeSubfolder(name) != nil || policy.CheckFileSafety(path.Base(name), name) != nil {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") || part == "__MACOSX" || policy.SkipDirName(part) {
			return false
		}
	}
	return true
}

// 7z start-header offsets are relative to byte 32. Validate both CRCs before
// accepting the metadata. Packed directories and member streams stay opaque.
func sample7zHeader(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	if len(sniff) < 32 {
		if mr.Size() >= 32 {
			return nil, ErrBudgetExceeded
		}
		return nil, ErrUnsupportedFile
	}
	le := binary.LittleEndian
	if crc32.ChecksumIEEE(sniff[12:32]) != le.Uint32(sniff[8:12]) {
		return nil, ErrUnsupportedFile
	}
	offset, size := le.Uint64(sniff[12:20]), le.Uint64(sniff[20:28])
	available := uint64(mr.Size() - 32)
	if offset > available || size > available-offset {
		return nil, ErrUnsupportedFile
	}
	if size > 256<<10 {
		return nil, ErrBudgetExceeded
	}
	begin := 32 + offset
	var header []byte
	if end := begin + size; end <= uint64(len(sniff)) {
		header = sniff[begin:end]
	} else {
		header = make([]byte, size)
		if _, err := mr.ReadAt(header, int64(begin)); err != nil {
			return nil, err
		}
	}
	if crc32.ChecksumIEEE(header) != le.Uint32(sniff[28:32]) {
		return nil, ErrUnsupportedFile
	}
	// Reject a visible 7z AES coder ID. Compressed headers can hide stream
	// properties so the result makes no assertion about payload encryption.
	if bytes.Contains(header, []byte{0x06, 0xf1, 0x07, 0x01}) {
		return nil, ErrEncryptedFile
	}
	return headerFacts("7z_header", "application/x-7z-compressed", map[string]any{
		"format": "7z", "version": fmt.Sprintf("%d.%d", sniff[6], sniff[7]),
		"packed_directory": len(header) > 0 && header[0] == 0x17,
	}), nil
}
