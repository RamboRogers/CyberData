// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/RamboRogers/cyberdata/v2/internal/policy"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

const (
	ExtractorVersion      = "cyberdata-portable-v1"
	DefaultMaxSourceBytes = 8 * 1024 * 1024 // 8 MiB aggregate source reads
	DefaultMaxTextTokens  = 2048
	DefaultMaxPDFPages    = 3
)

var (
	ErrBudgetExceeded  = errors.New("source read budget exceeded")
	ErrUnsupportedFile = errors.New("unsupported file format")
	ErrEncryptedFile   = errors.New("encrypted file")
	ErrInvalidSelector = errors.New("invalid or unsupported selector")
)

type Budget struct {
	MaxSourceBytes    int64
	MaxTextTokens     int
	MaxPDFPages       int
	RenderPDFScans    bool
	ImageMetadataOnly bool
	FFmpegPath        string
}

func DefaultBudget() Budget {
	return Budget{
		MaxSourceBytes: DefaultMaxSourceBytes,
		MaxTextTokens:  DefaultMaxTextTokens,
		MaxPDFPages:    DefaultMaxPDFPages,
	}
}

// MeteredReaderAt enforces an aggregate byte read cap across sequential reads and random seeks.
type MeteredReaderAt struct {
	r     io.ReaderAt
	size  int64
	limit int64
	read  atomic.Int64
}

func NewMeteredReaderAt(r io.ReaderAt, size, limit int64) *MeteredReaderAt {
	if limit <= 0 {
		limit = DefaultMaxSourceBytes
	}
	return &MeteredReaderAt{r: r, size: size, limit: limit}
}

func (m *MeteredReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	// ReaderAt permits concurrent calls. Reserve before reading, then refund
	// bytes not consumed at EOF. A short read always needs a non-nil error.
	for {
		used := m.read.Load()
		reserved := min(int64(len(p)), m.limit-used)
		if reserved <= 0 {
			return 0, ErrBudgetExceeded
		}
		if !m.read.CompareAndSwap(used, used+reserved) {
			continue
		}
		n, err := m.r.ReadAt(p[:reserved], off)
		m.read.Add(int64(n) - reserved)
		if err == nil && n < len(p) {
			return n, ErrBudgetExceeded
		}
		return n, err
	}
}

func (m *MeteredReaderAt) BytesRead() int64 { return m.read.Load() }
func (m *MeteredReaderAt) Size() int64      { return m.size }

type movieLayout struct{ mdat, mdatEnd, moov, moovEnd int64 }

// Result is the normalized output of bounded sampling.
type Result struct {
	movie           movieLayout
	PDF             *PDFDocument // internal sparse page images, never stored
	Method          string
	Text            string
	ImageJPEG       []byte
	Ranges          []store.SampleRange
	Truncated       bool
	Tokens          int
	TokenEstimated  bool
	SourceBytesRead int64
	SampleHash      string
	Facts           map[string]any
	MimeType        string
}

type Selector struct {
	Kind  string `json:"kind"` // "lines" | "pages" | "rows" | "slides" | "blocks"
	Start int    `json:"start"`
	Count int    `json:"count"`
	Sheet string `json:"sheet,omitempty"`
}

type ReadOutput struct {
	Kind         string            `json:"kind"`
	Content      string            `json:"content"`
	Range        store.SampleRange `json:"range"`
	Truncated    bool              `json:"truncated"`
	NextSelector *Selector         `json:"next_selector,omitempty"`
	Warnings     []string          `json:"warnings,omitempty"`
}

type SearchMatch struct {
	Locator  string   `json:"locator"`
	Snippet  string   `json:"snippet"`
	Selector Selector `json:"selector"`
}

// SupportedSelectors returns the read selectors supported for a given file family/extension.
func SupportedSelectors(family, ext string) []string {
	e := policy.ReaderExtension(ext)
	switch {
	case family == "pdf" || e == "pdf":
		return []string{"pages"}
	case e == "xlsx" || e == "xlsm" || e == "csv" || e == "tsv":
		return []string{"rows"}
	case e == "pptx" || e == "pptm":
		return []string{"slides"}
	case e == "docx" || e == "docm" || e == "odt" || e == "ods" || e == "odp" || e == "doc" || e == "rtf" || e == "html" || e == "htm" || e == "svg":
		return []string{"blocks"}
	case family == "text":
		return []string{"lines"}
	default:
		return []string{}
	}
}

// SampleFile extracts a bounded opening sample from an already-opened, authorized regular file.
func SampleFile(f *os.File, size int64, filename string, b Budget) (*Result, error) {
	if size <= 0 {
		return nil, ErrUnsupportedFile
	}
	if b.MaxSourceBytes <= 0 {
		b.MaxSourceBytes = DefaultMaxSourceBytes
		b.MaxTextTokens = DefaultMaxTextTokens
		b.MaxPDFPages = DefaultMaxPDFPages
	}
	mr := NewMeteredReaderAt(f, size, b.MaxSourceBytes)
	ext := policy.ReaderExtension(filepath.Ext(filename))

	// Sniff magic bytes (first 512 bytes)
	sniff := make([]byte, minInt64(512, size))
	n, _ := mr.ReadAt(sniff, 0)
	sniff = sniff[:n]
	mimeType := http.DetectContentType(sniff)

	var res *Result
	var err error

	switch {
	case bytes.HasPrefix(sniff, []byte("%PDF-")) || ext == "pdf":
		res, err = samplePDF(mr, b)
		if res != nil {
			res.MimeType = "application/pdf"
		}
	case bytes.HasPrefix(sniff, []byte("{\\rtf")) || ext == "rtf":
		res, err = sampleRTF(mr, b)
	case bytes.HasPrefix(sniff, []byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1}):
		res, err = sampleOLE(mr, ext, b)
	case ext == "pages" || ext == "numbers" || ext == "key":
		res, err = sampleIWork(mr, b)
	case ext == "docx" || ext == "docm":
		res, err = sampleDOCX(mr, b)
	case ext == "xlsx" || ext == "xlsm":
		res, err = sampleXLSX(mr, b)
	case ext == "pptx" || ext == "pptm":
		res, err = samplePPTX(mr, b)
	case ext == "odt" || ext == "ods" || ext == "odp":
		res, err = sampleODF(mr, ext, b)
	case ext == "epub":
		res, err = sampleEPUB(mr, b)
	case ext == "doc":
		if bytes.HasPrefix(sniff, []byte("{\\rtf")) {
			res, err = sampleRTF(mr, b)
		} else {
			res, err = sampleLegacyDoc(mr, b)
		}
	case isCR3(sniff) || isRawPhoto(ext, sniff):
		res, err = sampleRAW(mr, ext, sniff, b)
	case isJXL(sniff):
		res, err = sampleJXL(mr, sniff)
	case !isHEIF(sniff) && (movieSignature(ext, sniff) || bytes.HasPrefix(sniff, []byte("\x1a\x45\xdf\xa3")) || isExpandedMediaSignature(ext, sniff)):
		res, err = sampleOther(mr, ext, sniff, b)
	case isHEIF(sniff) || isImageExt(ext) || (ext != "svg" && strings.HasPrefix(mimeType, "image/")):
		res, err = sampleImage(mr, ext, b, sniff)
	case ext == "html" || ext == "htm":
		res, err = sampleHTML(mr, b)
	case ext == "csv" || ext == "tsv":
		res, err = sampleCSV(mr, ext == "tsv", b)
	case ext == "ipynb":
		res, err = sampleNotebook(mr, b)
	case ext == "eml":
		res, err = sampleEML(mr, b)
	case ext == "nfo":
		res, err = sampleNFO(mr, sniff, b)
	case ext == "xmp":
		res, err = sampleXMP(mr, sniff, b)
	case preferOther(ext, sniff):
		res, err = sampleOther(mr, ext, sniff, b)
	case isTextExt(ext) || looksLikeText(sniff):
		res, err = samplePlainText(mr, ext, b)
	default:
		res, err = sampleOther(mr, ext, sniff, b)
	}

	if err != nil {
		return nil, err
	}
	if b.FFmpegPath != "" && !b.ImageMetadataOnly {
		addMediaPreview(mr, res, b.FFmpegPath)
	}
	res.SourceBytesRead = mr.BytesRead()
	if res.MimeType == "" {
		res.MimeType = mimeType
	}
	if res.Facts == nil {
		res.Facts = map[string]any{}
	}
	if res.Text != "" {
		res.Text, res.Tokens, res.Truncated = trimToTokenBudget(res.Text, b.MaxTextTokens, res.Truncated)
		res.TokenEstimated = true
	}
	res.UpdateHash()
	return res, nil
}

func (res *Result) UpdateHash() {
	h := sha256.New()
	h.Write([]byte(res.Method))
	h.Write([]byte{0})
	h.Write([]byte(res.Text))
	if len(res.ImageJPEG) > 0 {
		h.Write(res.ImageJPEG)
	}
	res.SampleHash = hex.EncodeToString(h.Sum(nil)[:16])
}

// ReadRange performs an authorized, bounded range read on an opened file using the same format adapters.
func ReadRange(f *os.File, size int64, filename string, sel Selector) (*ReadOutput, error) {
	return ReadWithPages(f, size, filename, sel, nil)
}

func ReadWithPages(f *os.File, size int64, filename string, sel Selector, pages map[int]string) (*ReadOutput, error) {
	out, err := readRange(f, size, filename, sel, pages)
	if err != nil {
		return nil, err
	}
	if (sel.Kind != "" && sel.Kind != out.Kind) || (sel.Sheet != "" && !strings.EqualFold(sel.Sheet, out.Range.Sheet)) {
		return nil, ErrInvalidSelector
	}
	return out, nil
}

func readRange(f *os.File, size int64, filename string, sel Selector, pages map[int]string) (*ReadOutput, error) {
	if sel.Start < 1 {
		sel.Start = 1
	}
	if sel.Count < 1 {
		sel.Count = 40
	}
	if sel.Count > 200 {
		sel.Count = 200
	}
	// Allow up to 16 MiB metered read for explicit user/agent follow-up reads.
	mr := NewMeteredReaderAt(f, size, 16*1024*1024)
	ext := policy.ReaderExtension(filepath.Ext(filename))
	sniff := make([]byte, minInt64(512, size))
	n, _ := mr.ReadAt(sniff, 0)
	sniff = sniff[:n]

	switch {
	case bytes.HasPrefix(sniff, []byte("%PDF-")) || ext == "pdf":
		if sel.Kind == "" {
			sel.Kind = "pages"
		}
		if sel.Kind != "pages" {
			return nil, fmt.Errorf("%w: PDF requires kind=pages", ErrInvalidSelector)
		}
		if sel.Count > 5 {
			sel.Count = 5
		}
		return readPDFPages(mr, sel.Start, sel.Count, pages)
	case ext == "xlsx" || ext == "xlsm":
		return readXLSXRows(mr, sel.Sheet, sel.Start, sel.Count)
	case ext == "csv" || ext == "tsv":
		return readCSVRows(mr, ext == "tsv", sel.Start, sel.Count)
	case ext == "docx" || ext == "docm":
		return readDOCXBlocks(mr, sel.Start, sel.Count)
	case ext == "pptx" || ext == "pptm":
		return readPPTXSlides(mr, sel.Start, sel.Count)
	case ext == "odt" || ext == "ods" || ext == "odp":
		return readODFBlocks(mr, ext, sel.Start, sel.Count)
	case bytes.HasPrefix(sniff, []byte("{\\rtf")) || ext == "rtf":
		return readRTFBlocks(mr, sel.Start, sel.Count)
	case ext == "doc":
		return readLegacyDocBlocks(mr, sel.Start, sel.Count)
	case ext == "svg":
		doc, err := extractSVG(mr, sniff, false)
		if err != nil {
			return nil, err
		}
		return sliceBlocksOutput(doc.labels, sel.Start, sel.Count), nil
	case ext == "html" || ext == "htm":
		return readHTMLBlocks(mr, sel.Start, sel.Count)
	default:
		if isTextExt(ext) || looksLikeText(sniff) {
			return readTextLines(mr, sel.Start, sel.Count)
		}
		return nil, ErrUnsupportedFile
	}
}

// FindInFile searches within a single authorized file beyond the opening sample (fills buried-evidence gap!).
func FindInFile(f *os.File, size int64, filename string, query string, maxHits int) ([]SearchMatch, error) {
	return FindWithPages(f, size, filename, query, maxHits, nil)
}

func FindWithPages(f *os.File, size int64, filename string, query string, maxHits int, pages map[int]string) ([]SearchMatch, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	if maxHits <= 0 || maxHits > 25 {
		maxHits = 10
	}
	mr := NewMeteredReaderAt(f, size, 24*1024*1024)
	ext := policy.ReaderExtension(filepath.Ext(filename))
	sniff := make([]byte, minInt64(512, size))
	n, _ := mr.ReadAt(sniff, 0)
	sniff = sniff[:n]

	switch {
	case bytes.HasPrefix(sniff, []byte("%PDF-")) || ext == "pdf":
		return findInPDF(mr, query, maxHits, pages)
	case ext == "docx" || ext == "docm":
		return findInDOCX(mr, query, maxHits)
	case ext == "xlsx" || ext == "xlsm":
		return findInXLSX(mr, query, maxHits)
	case ext == "csv" || ext == "tsv":
		return findInCSV(mr, ext == "tsv", query, maxHits)
	case ext == "odt" || ext == "ods" || ext == "odp":
		blocks, err := extractODFBlocks(mr)
		if err != nil {
			return nil, err
		}
		return searchInBlocks(blocks, query, maxHits), nil
	case ext == "pptx" || ext == "pptm":
		return findInPPTX(mr, query, maxHits)
	case bytes.HasPrefix(sniff, []byte("{\\rtf")) || ext == "rtf":
		return findInRTF(mr, query, maxHits)
	case ext == "doc":
		return findInLegacyDoc(mr, query, maxHits)
	case ext == "svg":
		doc, err := extractSVG(mr, sniff, false)
		if err != nil {
			return nil, err
		}
		return searchInBlocks(doc.labels, query, maxHits), nil
	case ext == "html" || ext == "htm":
		return findInHTML(mr, query, maxHits)
	default:
		if isTextExt(ext) || looksLikeText(sniff) {
			return findInText(mr, query, maxHits)
		}
		return nil, ErrUnsupportedFile
	}
}

// Select logical records, including multi-line fields, just as readCSVRows does.
func findInCSV(mr *MeteredReaderAt, tsv bool, query string, maxHits int) ([]SearchMatch, error) {
	cr := csv.NewReader(io.NewSectionReader(mr, 0, mr.Size()))
	cr.FieldsPerRecord = -1
	if tsv {
		cr.Comma = '\t'
	}
	lower := strings.ToLower(query)
	var hits []SearchMatch
	for row := 1; len(hits) < maxHits; row++ {
		record, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		text := strings.Join(record, " | ")
		if strings.Contains(strings.ToLower(text), lower) {
			hits = append(hits, SearchMatch{
				Locator:  fmt.Sprintf("row %d", row),
				Snippet:  makeSnippet(text, query),
				Selector: Selector{Kind: "rows", Start: row, Count: 15},
			})
		}
	}
	return hits, nil
}

func estimateTokens(s string) int {
	if s == "" {
		return 0
	}
	// Conservative approximation: ~4 chars per token
	n := (len(s) + 3) / 4
	words := len(strings.Fields(s))
	if words > n {
		return words
	}
	return n
}

func trimToTokenBudget(s string, maxTokens int, alreadyTrunc bool) (string, int, bool) {
	if maxTokens <= 0 {
		maxTokens = DefaultMaxTextTokens
	}
	maxBytes := maxTokens * 4
	if len(s) <= maxBytes {
		return s, estimateTokens(s), alreadyTrunc
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut]), maxTokens, true
}

func isTextExt(ext string) bool {
	switch ext {
	case "txt", "md", "mdx", "rst", "log", "json", "jsonl", "yaml", "yml", "toml", "ini", "cfg", "conf",
		"xml", "css", "js", "ts", "jsx", "tsx", "mjs", "cjs", "py", "go", "rs", "java", "c", "h", "cpp",
		"hpp", "cs", "rb", "php", "pl", "sh", "bash", "zsh", "sql", "tex", "org",
		"nfo", "xmp", "srt", "vtt", "ass", "ssa", "lrc", "cue", "m3u", "m3u8", "pls":
		return true
	}
	return false
}

func isImageExt(ext string) bool {
	switch ext {
	case "jpg", "jpeg", "png", "gif", "webp", "tif", "tiff", "psd", "bmp", "heic", "heif", "avif", "jxl":
		return true
	}
	return false
}

func looksLikeText(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	if !utf8.Valid(b) {
		return false
	}
	ctrl := 0
	for _, c := range b {
		if c == 0 {
			return false
		}
		if c < 32 && c != '\n' && c != '\r' && c != '\t' {
			ctrl++
		}
	}
	return float64(ctrl)/float64(len(b)) < 0.05
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func makeSnippet(text, query string) string {
	lower := strings.ToLower(text)
	qLower := strings.ToLower(query)
	idx := strings.Index(lower, qLower)
	if idx < 0 {
		if len(text) > 200 {
			return text[:200] + "..."
		}
		return text
	}
	start := idx - 80
	if start < 0 {
		start = 0
	}
	for start > 0 && !utf8.RuneStart(text[start]) {
		start--
	}
	end := idx + len(query) + 120
	if end > len(text) {
		end = len(text)
	}
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end++
	}
	snip := strings.Join(strings.Fields(text[start:end]), " ")
	if start > 0 {
		snip = "…" + snip
	}
	if end < len(text) {
		snip = snip + "…"
	}
	return snip
}
