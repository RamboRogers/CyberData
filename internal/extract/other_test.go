// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"net/url"
	"os"
	"strings"
	"testing"
)

// Match SampleFile's initial sniff without relying on a path or the host OS.
func probeOther(data []byte, ext string, limit int64) (*Result, error) {
	mr := NewMeteredReaderAt(bytes.NewReader(data), int64(len(data)), limit)
	sniff := make([]byte, min(len(data), 512))
	n, _ := mr.ReadAt(sniff, 0)
	return sampleOther(mr, ext, sniff[:n], DefaultBudget())
}

func otherZIP(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for name, value := range entries {
		w, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write([]byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestZIPDirectoryBoundedAndFiltered(t *testing.T) {
	archive := otherZIP(t, map[string]string{
		"documents/report.txt":         "NEVER READ",
		"documents/~$report.docx":      "temporary owner",
		"notes.pdf.download/notes.pdf": "partial",
		"movie.mp4.part":               "partial",
		"../../escape.txt":             "unsafe",
		"notes/.env":                   "private",
		"keys/id_rsa":                  "private",
		"/absolute":                    "private",
		"__MACOSX/.DS_Store":           "noise",
		"credentials.json":             "secret",
	})
	result, err := probeOther(archive, "zip", 0)
	if err != nil || result.Method != "zip_directory" || result.Text != "documents/report.txt" || result.Facts["visible_files"] != 1 {
		t.Fatalf("directory: %+v, %v", result, err)
	}
	if _, err = probeOther(archive, "zip", 512); err != ErrBudgetExceeded {
		t.Fatalf("budget: %v", err)
	}
	// Encryption in the final directory record must block the whole listing.
	i := bytes.LastIndex(archive, []byte("PK\x01\x02"))
	archive[i+8] |= 1
	if _, err = probeOther(archive, "zip", 0); err != ErrEncryptedFile {
		t.Fatalf("encrypted: %v", err)
	}
}

func Test7zHeaderOnly(t *testing.T) {
	make7z := func(header []byte) []byte {
		start := make([]byte, 32)
		copy(start, []byte("7z\xbc\xaf\x27\x1c\x00\x04"))
		binary.LittleEndian.PutUint64(start[20:], uint64(len(header)))
		binary.LittleEndian.PutUint32(start[28:], crc32.ChecksumIEEE(header))
		binary.LittleEndian.PutUint32(start[8:], crc32.ChecksumIEEE(start[12:]))
		return append(start, header...)
	}
	data := make7z([]byte{1, 0})
	out, err := probeOther(data, "7z", int64(len(data)))
	if err != nil || out.Method != "7z_header" || out.Text != "" || out.Facts["version"] != "0.4" {
		t.Fatalf("metadata: %+v %v", out, err)
	}
	data[8] ^= 1
	if _, err := probeOther(data, "7z", 0); err != ErrUnsupportedFile {
		t.Fatalf("invalid checksum: %v", err)
	}
	if _, err := probeOther(make7z([]byte{0x17, 0x24, 0x06, 0xf1, 0x07, 0x01}), "7z", 0); err != ErrEncryptedFile {
		t.Fatalf("AES header: %v", err)
	}
}

func TestDiagramLabels(t *testing.T) {
	xml := `<mxGraphModel><root><mxCell value="&lt;b&gt;Scale&lt;/b&gt; up"/><object label="Memory"/></root></mxGraphModel>`
	var flated bytes.Buffer
	w, _ := flate.NewWriter(&flated, flate.DefaultCompression)
	w.Write([]byte(url.PathEscape(xml)))
	w.Close()
	for _, inner := range []string{xml, base64.StdEncoding.EncodeToString(flated.Bytes())} {
		data := []byte("<mxfile><diagram name=\"Architecture\">" + inner + "</diagram></mxfile>")
		out, err := probeOther(data, "drawio", int64(len(data)))
		if err != nil || out.Text != "Architecture\nScale up\nMemory" {
			t.Fatalf("diagram: %+v %v", out, err)
		}
	}
	out, err := probeOther([]byte(`<svg><title>Progress</title><script>private</script><text><tspan>Chart</tspan></text></svg>`), "svg", 0)
	if err != nil || out.Text != "Progress\nChart" {
		t.Fatalf("SVG: %+v %v", out, err)
	}
}

func TestDiagramLimitAndNoNestedInflate(t *testing.T) {
	wrap := func(text string) string {
		var buf bytes.Buffer
		w, _ := flate.NewWriter(&buf, flate.BestSpeed)
		w.Write([]byte(text))
		w.Close()
		return "<mxfile><diagram>" + base64.StdEncoding.EncodeToString(buf.Bytes()) + "</diagram></mxfile>"
	}
	for _, tc := range []struct {
		data string
		want error
	}{
		{wrap(strings.Repeat("a", (2<<20)+1)), ErrBudgetExceeded},
		{wrap(wrap(`<mxCell value="hidden"/>`)), ErrUnsupportedFile},
	} {
		if _, err := probeOther([]byte(tc.data), "drawio", 0); err != tc.want {
			t.Fatalf("unexpected expansion outcome: %v", err)
		}
	}
}

func TestThemeAndUTF16(t *testing.T) {
	theme := otherZIP(t, map[string]string{"theme/theme/theme1.xml": `<theme name="Grove"><latin typeface="Serif"/></theme>`, "secret.txt": "NOT SELECTED"})
	out, err := probeOther(theme, "thmx", 0)
	if err != nil || out.Text != "Grove\nSerif" {
		t.Fatalf("theme: %+v %v", out, err)
	}
	out, err = probeOther([]byte{0xff, 0xfe, 'H', 0, 'i', 0, '!', 0}, "", 0)
	if err != nil || out.Text != "Hi!" {
		t.Fatalf("UTF-16: %+v %v", out, err)
	}
	if _, err = probeOther([]byte{0xff, 0x00, 0x05, 0xed}, "", 0); err != ErrUnsupportedFile {
		t.Fatal("opaque binary counted as a preview")
	}
}

func mediaBox(kind string, components ...[]byte) []byte {
	data := []byte("    " + kind)
	for _, p := range components {
		data = append(data, p...)
	}
	binary.BigEndian.PutUint32(data, uint32(len(data)))
	return data
}

func TestMovieMetadataSkipsPayload(t *testing.T) {
	// A large payload before the index must fit in a 1 KiB source budget.
	makeMovie := func(codec string) []byte {
		be := binary.BigEndian
		movie := make([]byte, 20)
		be.PutUint32(movie[12:], 1000)
		be.PutUint32(movie[16:], 3500)
		track := make([]byte, 84)
		be.PutUint32(track[76:], 1920<<16)
		be.PutUint32(track[80:], 1080<<16)
		description := mediaBox("stsd", []byte{0, 0, 0, 0, 0, 0, 0, 1}, mediaBox(codec))
		trak := mediaBox("trak", mediaBox("tkhd", track), mediaBox("mdia", mediaBox("minf", mediaBox("stbl", description))))
		return bytes.Join([][]byte{mediaBox("ftyp", []byte("isom0000")), mediaBox("mdat", make([]byte, 1<<20)), mediaBox("moov", mediaBox("mvhd", movie), trak)}, nil)
	}
	data := makeMovie("avc1")
	out, err := probeOther(data, "mp4", 1024)
	if err != nil || out.Facts["duration_ms"] != uint64(3500) || out.Facts["width"] != uint32(1920) || out.Facts["height"] != uint32(1080) || !strings.Contains(strings.Join(out.Facts["codecs"].([]string), " "), "avc1") {
		t.Fatalf("movie %+v, %v", out, err)
	}
	if _, err := probeOther(makeMovie("encv"), "mp4", 1024); err != ErrEncryptedFile {
		t.Fatal("protected track accepted")
	}
	if _, err := probeOther(data, "mp4", 520); err != ErrBudgetExceeded {
		t.Fatalf("budget %v", err)
	}
	if _, err := probeOther(data[:100], "mp4", 1024); err != ErrUnsupportedFile {
		t.Fatalf("truncated movie %v", err)
	}
}

func TestSampleOtherDispatchAndCoverage(t *testing.T) {
	for _, tt := range []struct {
		name           string
		input          []byte
		method, marker string
	}{
		{"diagram.drawio", []byte(`<mxGraphModel><root><mxCell value="Route 4"/></root></mxGraphModel>`), "drawio_labels", "Route 4"},
		{"graphic.svg", []byte(`<svg><text><tspan>Coverage</tspan></text></svg>`), "svg_labels", "Coverage"},
		{"list.zip", otherZIP(t, map[string]string{"sub/fixture.txt": "private content", "empty.txt": ""}), "zip_directory", "sub/fixture.txt"},
		{"sheet.txt", []byte{0xfe, 0xff, 0, 'o', 0, 'k'}, "utf16_text", "ok"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file, err := os.CreateTemp(t.TempDir(), "sample")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if _, err = file.Write(tt.input); err != nil {
				t.Fatal(err)
			}
			budget := DefaultBudget()
			sample, err := SampleFile(file, int64(len(tt.input)), tt.name, budget)
			if err != nil || sample.Method != tt.method || sample.Text != tt.marker || len(sample.Ranges) != 1 || sample.SourceBytesRead <= 0 || sample.SourceBytesRead > budget.MaxSourceBytes || sample.SampleHash == "" {
				t.Fatalf("dispatch: %+v, %v", sample, err)
			}
		})
	}
}
