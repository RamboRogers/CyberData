// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

// Read only the top-level document streams in a Microsoft Compound File.
// Never walk embedded objects, macros, or the unallocated sectors of the file.
type oleEntry struct {
	first uint32
	size  uint64
}

type oleFile struct {
	source  *MeteredReaderAt
	sector  int
	fat     []uint32
	streams map[string]oleEntry
	miniFAT oleEntry
	root    oleEntry
}

var errBadOLE = errors.New("invalid compound document")

const oleEnd = 0xfffffffe

func ole16(b []byte) uint16 { return binary.LittleEndian.Uint16(b) }
func ole32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }

func oleString(b []byte, wide bool) string {
	stride := 1
	if wide {
		stride = 2
	}
	u := make([]uint16, len(b)/stride)
	for i := range u {
		if wide {
			u[i] = ole16(b[i*2:])
		} else {
			u[i] = uint16(b[i])
		}
	}
	return string(utf16.Decode(u))
}

func (f *oleFile) sectorData(id uint32) ([]byte, error) {
	off := (int64(id) + 1) * int64(f.sector)
	if off+int64(f.sector) > f.source.Size() {
		return nil, errBadOLE
	}
	buf := make([]byte, f.sector)
	_, err := f.source.ReadAt(buf, off)
	return buf, err
}

// The chain for a directory ends at ENDOFCHAIN. Ordinary streams may
// require only a prefix, so stop at the requested length.
func (f *oleFile) chain(id uint32, limit int, directory bool) ([]byte, error) {
	seen := map[uint32]bool{}
	var out []byte
	for id != oleEnd {
		if int64(id) >= int64(len(f.fat)) || seen[id] {
			return nil, errBadOLE
		}
		seen[id] = true
		if len(out) >= limit {
			return nil, ErrBudgetExceeded
		}
		chunk, err := f.sectorData(id)
		if err != nil {
			return nil, err
		}
		out = append(out, chunk...)
		if !directory && len(out) >= limit {
			return out[:limit], nil
		}
		id = f.fat[id]
	}
	if !directory || len(out) == 0 {
		return nil, errBadOLE
	}
	return out, nil
}

func (f *oleFile) read(e oleEntry, limit int) ([]byte, error) {
	if e.size == 0 || e.size > uint64(f.source.Size()) {
		return nil, errBadOLE
	}
	n := int(min(e.size, uint64(limit)))
	if e.size >= 4096 {
		return f.chain(e.first, n, false)
	}
	if f.miniFAT.size == 0 || f.root.size == 0 {
		return nil, errBadOLE
	}
	if f.miniFAT.size > 1<<20 || f.root.size > 4<<20 {
		return nil, ErrBudgetExceeded
	}
	fat, err := f.chain(f.miniFAT.first, int(f.miniFAT.size), false)
	if err != nil {
		return nil, err
	}
	data, err := f.chain(f.root.first, int(f.root.size), false)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, n)
	seen := map[uint32]bool{}
	for id := e.first; len(out) < n; id = ole32(fat[int(id)*4:]) {
		if uint64(id) >= uint64(len(fat)/4) || uint64(id) >= uint64(len(data)/64) || seen[id] {
			return nil, errBadOLE
		}
		seen[id] = true
		start := int(id) * 64
		out = append(out, data[start:start+min(64, n-len(out))]...)
	}
	return out, nil
}

func openOLE(mr *MeteredReaderAt) (*oleFile, error) {
	h := make([]byte, 512)
	if _, err := mr.ReadAt(h, 0); err != nil {
		return nil, err
	}
	if !bytes.Equal(h[:8], []byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1}) ||
		ole16(h[28:]) != 0xfffe || ole16(h[32:]) != 6 || ole32(h[56:]) != 4096 {
		return nil, errBadOLE
	}
	version, shift := ole16(h[26:]), ole16(h[30:])
	if !(version == 3 && shift == 9 || version == 4 && shift == 12) {
		return nil, errBadOLE
	}
	f := &oleFile{source: mr, sector: 1 << shift, streams: map[string]oleEntry{}}
	f.miniFAT = oleEntry{ole32(h[60:]), uint64(ole32(h[64:])) * uint64(f.sector)}
	// 109 direct DIFAT entries cover a v3 file of almost 7 MiB. Follow
	// additional DIFAT sectors for larger documents, within a metadata cap.
	numFAT := ole32(h[44:])
	if numFAT == 0 {
		return nil, errBadOLE
	}
	if uint64(numFAT)*uint64(f.sector) > 1<<20 {
		return nil, ErrBudgetExceeded
	}
	ids := h[76:]
	next := ole32(h[68:])
	seen := map[uint32]bool{}
	for range numFAT {
		if len(ids) == 0 {
			block, err := f.sectorData(next)
			if err != nil {
				return nil, err
			}
			ids = block[:f.sector-4]
			next = ole32(block[f.sector-4:])
		}
		id := ole32(ids)
		ids = ids[4:]
		if seen[id] {
			return nil, errBadOLE
		}
		seen[id] = true
		block, err := f.sectorData(id)
		if err != nil {
			return nil, err
		}
		for i := 0; i < len(block); i += 4 {
			f.fat = append(f.fat, ole32(block[i:]))
		}
	}
	directory, err := f.chain(ole32(h[48:]), 1<<20, true)
	if err != nil {
		return nil, err
	}
	if directory[66] != 5 {
		return nil, errBadOLE
	}
	entry := func(rec []byte) oleEntry {
		size := binary.LittleEndian.Uint64(rec[120:])
		if version == 3 {
			size = uint64(uint32(size))
		}
		return oleEntry{ole32(rec[116:]), size}
	}
	f.root = entry(directory)
	stack := []uint32{ole32(directory[76:])}
	visited := map[uint32]bool{}
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if id == 0xffffffff {
			continue
		}
		if id >= uint32(len(directory)/128) || visited[id] || id == 0 {
			return nil, errBadOLE
		}
		visited[id] = true
		rec := directory[int(id)*128:]
		stack = append(stack, ole32(rec[68:]), ole32(rec[72:]))
		if rec[66] == 1 {
			continue
		}
		size := int(ole16(rec[64:]))
		if rec[66] != 2 || size < 4 || size > 64 || size%2 != 0 || ole16(rec[size-2:]) != 0 {
			return nil, errBadOLE
		}
		name := strings.ToLower(oleString(rec[:size-2], true))
		switch name {
		case "encryptioninfo", "encryptedpackage", "encryptedsummary":
			return nil, ErrEncryptedFile
		}
		if _, duplicate := f.streams[name]; duplicate {
			return nil, errBadOLE
		}
		f.streams[name] = entry(rec)
	}
	return f, nil
}

// Check Word's FibBase before allowing the older text-only DOC extractor.
func checkOLEEncryption(mr *MeteredReaderAt) error {
	f, err := openOLE(mr)
	if err != nil {
		return err
	}
	word, ok := f.streams["worddocument"]
	if !ok {
		return ErrUnsupportedFile
	}
	h, err := f.read(word, 12)
	if err != nil {
		return err
	}
	if len(h) < 12 {
		return errBadOLE
	}
	if ole16(h[10:])&0x8100 != 0 {
		return ErrEncryptedFile
	}
	return nil
}

func sampleOLE(mr *MeteredReaderAt, ext string, b Budget) (*Result, error) {
	f, err := openOLE(mr)
	if err != nil {
		return nil, err
	}
	if workbook, ok := f.streams["workbook"]; ok {
		return f.workbook(workbook, b)
	}
	if book, ok := f.streams["book"]; ok {
		return f.workbook(book, b)
	}
	if ppt, ok := f.streams["powerpoint document"]; ok {
		return f.presentation(ppt, b)
	}
	if _, ok := f.streams["worddocument"]; ok {
		return sampleLegacyDoc(mr, b)
	}
	return nil, ErrUnsupportedFile
}

// A BIFF8 string may carry rich-text formatting runs or phonetic data.
// Only the visible characters are searchable. A split SST entry is a
// partial sample; never reinterpret its continuation bytes as a new string.
func biffString(b []byte) (string, int, bool) {
	if len(b) < 3 {
		return "", 0, false
	}
	n, flags := int(ole16(b)), b[2]
	pos, tail := 3, 0
	if flags&8 != 0 {
		if len(b) < pos+2 {
			return "", 0, false
		}
		tail += 4 * int(ole16(b[pos:]))
		pos += 2
	}
	if flags&4 != 0 {
		if len(b) < pos+4 || uint64(ole32(b[pos:])) > uint64(len(b)) {
			return "", 0, false
		}
		tail += int(ole32(b[pos:]))
		pos += 4
	}
	if flags&1 != 0 {
		n *= 2
	}
	if pos+n+tail > len(b) {
		return "", 0, false
	}
	return oleString(b[pos:pos+n], flags&1 != 0), pos + n + tail, true
}

func biffRK(r uint32) string {
	n := math.Float64frombits(uint64(r&^3) << 32)
	if r&2 != 0 {
		n = float64(int32(r) >> 2)
	}
	if r&1 != 0 {
		n /= 100
	}
	return strconv.FormatFloat(n, 'g', -1, 64)
}

func (f *oleFile) workbook(entry oleEntry, b Budget) (*Result, error) {
	data, err := f.read(entry, 4<<20)
	if err != nil {
		return nil, err
	}
	if len(data) < 8 || ole16(data) != 0x0809 || ole16(data[6:]) != 5 {
		return nil, ErrUnsupportedFile
	}
	biff8 := ole16(data[4:]) == 0x0600
	offset := 0
	var sheet string
	var shared []string
	truncated := uint64(len(data)) < entry.size
	for pos := 0; ; {
		if pos+4 > len(data) {
			return nil, errBadOLE
		}
		id, n := ole16(data[pos:]), int(ole16(data[pos+2:]))
		pos += 4
		if pos+n > len(data) {
			return nil, errBadOLE
		}
		rec := data[pos : pos+n]
		pos += n
		switch id {
		case 0x2f:
			return nil, ErrEncryptedFile // FILEPASS precedes worksheet data
		case 0x0a: // EOF of workbook globals
			if offset == 0 {
				return nil, ErrUnsupportedFile
			}
			if offset < pos || offset+8 > len(data) {
				if truncated {
					return nil, ErrBudgetExceeded
				}
				return nil, errBadOLE
			}
			return biffRows(data[offset:], sheet, shared, biff8, truncated, b)
		case 0x85: // first visible worksheet
			if offset != 0 || n < 7 || rec[4] != 0 || rec[5] != 0 {
				continue
			}
			offset = int(ole32(rec))
			start, length, wide := 7, int(rec[6]), false
			if biff8 && n >= 8 {
				start = 8
				wide = rec[7]&1 != 0
			}
			if wide {
				length *= 2
			}
			if start+length > n {
				return nil, errBadOLE
			}
			sheet = oleString(rec[start:start+length], wide)
		case 0xfc:
			if n < 8 {
				return nil, errBadOLE
			}
			for count, at := ole32(rec[4:]), 8; count > 0; count-- {
				value, used, ok := biffString(rec[at:])
				if !ok {
					truncated = true
					break
				}
				shared = append(shared, value)
				at += used
			}
		}
	}
}

func biffRows(data []byte, sheet string, shared []string, biff8, truncated bool, b Budget) (*Result, error) {
	if len(data) < 8 || ole16(data) != 0x0809 || ole16(data[6:]) != 0x10 {
		return nil, errBadOLE
	}
	var lines []string
	var first, last, total int
	for pos := 0; pos+4 <= len(data); {
		id, n := ole16(data[pos:]), int(ole16(data[pos+2:]))
		pos += 4
		if pos+n > len(data) {
			truncated = true
			break
		}
		rec := data[pos : pos+n]
		pos += n
		if id == 0x0a {
			break
		}
		if id == 0x2f {
			return nil, ErrEncryptedFile
		}
		if n < 6 {
			continue
		}
		row, col := int(ole16(rec))+1, int(ole16(rec[2:]))+1
		var cell string
		switch id {
		case 0xfd:
			if n < 10 || uint64(ole32(rec[6:])) >= uint64(len(shared)) {
				truncated = true
				continue
			}
			cell = shared[ole32(rec[6:])]
		case 0x204:
			if biff8 {
				cell, _, _ = biffString(rec[6:])
			} else if n >= 8 && int(ole16(rec[6:])) <= n-8 {
				cell = oleString(rec[8:8+int(ole16(rec[6:]))], false)
			}
		case 0x203:
			if n >= 14 {
				cell = strconv.FormatFloat(math.Float64frombits(binary.LittleEndian.Uint64(rec[6:])), 'g', -1, 64)
			}
		case 0x27e:
			if n >= 10 {
				cell = biffRK(ole32(rec[6:]))
			}
		default:
			continue
		}
		if strings.TrimSpace(cell) == "" {
			continue
		}
		if len(lines) >= 256 || total > 32768 || (first != 0 && row >= first+40) {
			truncated = true
			break
		}
		if first == 0 {
			first = row
		}
		last = max(row, last)
		total += len(cell)
		lines = append(lines, "R"+strconv.Itoa(row)+"C"+strconv.Itoa(col)+" "+cell)
	}
	if len(lines) == 0 {
		return nil, ErrUnsupportedFile
	}
	return &Result{Method: "xls_cells", Text: strings.Join(lines, "\n"), Truncated: truncated,
		Ranges: []store.SampleRange{{Kind: "rows", Start: first, End: last, Sheet: sheet}},
		Facts:  map[string]any{"sheet_names": []string{sheet}}, MimeType: "application/vnd.ms-excel"}, nil
}

// PowerPoint uses nested RecordHeaders. Descend only into record containers
// and the OfficeArt client textbox payload. Skip image blobs and objects.
func (f *oleFile) presentation(e oleEntry, b Budget) (*Result, error) {
	if current, ok := f.streams["current user"]; ok {
		u, err := f.read(current, 20)
		if err != nil {
			return nil, err
		}
		if len(u) < 20 {
			return nil, errBadOLE
		}
		if ole32(u[12:]) == 0xf3d1c4df {
			return nil, ErrEncryptedFile
		}
		if ole32(u[12:]) != 0xe391c05f {
			return nil, errBadOLE
		}
	}
	data, err := f.read(e, 4<<20)
	if err != nil {
		return nil, err
	}
	var blocks []string
	total := 0
	truncated := uint64(len(data)) < e.size
	var walk func([]byte, int) error
	walk = func(buf []byte, depth int) error {
		if depth > 32 {
			return ErrBudgetExceeded
		}
		for len(buf) >= 8 {
			if len(blocks) >= 64 || total >= 32768 {
				truncated = true
				return nil
			}
			ver, typ, n := ole16(buf)&15, ole16(buf[2:]), uint64(ole32(buf[4:]))
			buf = buf[8:]
			if n > uint64(len(buf)) {
				if truncated {
					return nil
				}
				return errBadOLE
			}
			payload := buf[:n]
			buf = buf[n:]
			switch {
			case typ == 0x0fa0 || typ == 0x0fa8:
				if typ == 0xfa0 && n%2 != 0 {
					return errBadOLE
				}
				s := strings.TrimSpace(oleString(payload[:min(len(payload), 32768)], typ == 0xfa0))
				if s != "" {
					blocks = append(blocks, s)
					total += len(s)
				}
			case ver == 15 || typ == 0xf00d:
				if err := walk(payload, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(data, 0); err != nil {
		return nil, err
	}
	if len(blocks) == 0 {
		return nil, ErrUnsupportedFile
	}
	return &Result{Method: "ppt_text", Text: strings.Join(blocks, "\n\n"), Truncated: truncated,
		Ranges:   []store.SampleRange{{Kind: "blocks", Start: 1, End: len(blocks)}},
		MimeType: "application/vnd.ms-powerpoint"}, nil
}
