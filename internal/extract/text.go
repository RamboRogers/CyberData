// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/mail"
	"strings"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
	"golang.org/x/net/html"
)

func readBoundedPrefix(mr *MeteredReaderAt, maxBytes int64) ([]byte, bool, error) {
	toRead := minInt64(mr.Size(), maxBytes)
	buf := make([]byte, toRead)
	n, err := mr.ReadAt(buf, 0)
	if err != nil && err != io.EOF && err != ErrBudgetExceeded {
		return nil, false, err
	}
	buf = buf[:n]
	// Strip UTF-8 BOM
	buf = bytes.TrimPrefix(buf, []byte{0xEF, 0xBB, 0xBF})
	return buf, int64(n) < mr.Size(), nil
}

func samplePlainText(mr *MeteredReaderAt, ext string, b Budget) (*Result, error) {
	maxBytes := int64(b.MaxTextTokens * 6)
	if maxBytes < 16384 {
		maxBytes = 16384
	}
	buf, trunc, err := readBoundedPrefix(mr, maxBytes)
	if err != nil {
		return nil, err
	}
	raw := string(buf)
	lines := strings.Split(raw, "\n")

	var headings []string
	var title string
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "#") {
			h := strings.TrimSpace(strings.TrimLeft(t, "#"))
			if h != "" {
				if title == "" {
					title = h
				}
				if len(headings) < 12 {
					headings = append(headings, h)
				}
			}
		}
	}

	facts := map[string]any{}
	if title != "" {
		facts["title"] = title
	}
	if len(headings) > 0 {
		facts["headings"] = headings
	}

	return &Result{
		Method:    "text",
		Text:      strings.TrimSpace(raw),
		Ranges:    []store.SampleRange{{Kind: "lines", Start: 1, End: len(lines)}},
		Truncated: trunc,
		Facts:     facts,
	}, nil
}

func readTextLines(mr *MeteredReaderAt, start, count int) (*ReadOutput, error) {
	r := io.NewSectionReader(mr, 0, mr.Size())
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)

	var out []string
	lineNo := 0
	endLine := start + count - 1
	hasMore := false
	for sc.Scan() {
		lineNo++
		if lineNo < start {
			continue
		}
		if lineNo > endLine {
			hasMore = true
			break
		}
		out = append(out, sc.Text())
	}
	actualEnd := start + len(out) - 1
	if len(out) == 0 {
		actualEnd = start
	}
	ro := &ReadOutput{
		Kind:      "lines",
		Content:   strings.Join(out, "\n"),
		Range:     store.SampleRange{Kind: "lines", Start: start, End: actualEnd},
		Truncated: hasMore,
	}
	if hasMore {
		ro.NextSelector = &Selector{Kind: "lines", Start: endLine + 1, Count: count}
	}
	return ro, nil
}

func findInText(mr *MeteredReaderAt, query string, maxHits int) ([]SearchMatch, error) {
	r := io.NewSectionReader(mr, 0, mr.Size())
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	qLower := strings.ToLower(query)
	var hits []SearchMatch
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := sc.Text()
		if strings.Contains(strings.ToLower(line), qLower) {
			start := lineNo - 2
			if start < 1 {
				start = 1
			}
			hits = append(hits, SearchMatch{
				Locator:  fmt.Sprintf("line %d", lineNo),
				Snippet:  makeSnippet(line, query),
				Selector: Selector{Kind: "lines", Start: start, Count: 15},
			})
			if len(hits) >= maxHits {
				break
			}
		}
	}
	return hits, nil
}

// --- HTML ---

func extractHTMLTextAndFacts(r io.Reader) (string, string, []string) {
	z := html.NewTokenizer(r)
	var b strings.Builder
	var title string
	var headings []string
	skipDepth := 0
	inTitle := false
	inHeading := false
	var headingBuf strings.Builder

	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		switch tt {
		case html.StartTagToken:
			tn, _ := z.TagName()
			tag := strings.ToLower(string(tn))
			switch tag {
			case "script", "style", "template", "noscript", "svg":
				skipDepth++
			case "title":
				inTitle = true
			case "h1", "h2", "h3":
				inHeading = true
				headingBuf.Reset()
			case "p", "div", "li", "tr", "br", "section", "article":
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
			}
		case html.EndTagToken:
			tn, _ := z.TagName()
			tag := strings.ToLower(string(tn))
			switch tag {
			case "script", "style", "template", "noscript", "svg":
				if skipDepth > 0 {
					skipDepth--
				}
			case "title":
				inTitle = false
			case "h1", "h2", "h3":
				inHeading = false
				h := strings.TrimSpace(headingBuf.String())
				if h != "" && len(headings) < 12 {
					headings = append(headings, h)
				}
			}
		case html.TextToken:
			if skipDepth > 0 {
				continue
			}
			txt := strings.Join(strings.Fields(string(z.Text())), " ")
			if txt == "" {
				continue
			}
			if inTitle && title == "" {
				title = txt
				continue
			}
			if inHeading {
				if headingBuf.Len() > 0 {
					headingBuf.WriteByte(' ')
				}
				headingBuf.WriteString(txt)
			}
			if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
				b.WriteByte(' ')
			}
			b.WriteString(txt)
			if b.Len() > 64*1024 {
				return strings.TrimSpace(b.String()), title, headings
			}
		}
	}
	return strings.TrimSpace(b.String()), title, headings
}

func sampleHTML(mr *MeteredReaderAt, b Budget) (*Result, error) {
	buf, trunc, err := readBoundedPrefix(mr, 512*1024)
	if err != nil {
		return nil, err
	}
	text, title, headings := extractHTMLTextAndFacts(bytes.NewReader(buf))
	facts := map[string]any{}
	if title != "" {
		facts["title"] = title
	}
	if len(headings) > 0 {
		facts["headings"] = headings
	}
	blocks := splitBlocks(text)
	return &Result{
		Method:    "html_text",
		Text:      text,
		Ranges:    []store.SampleRange{{Kind: "blocks", Start: 1, End: len(blocks)}},
		Truncated: trunc,
		Facts:     facts,
		MimeType:  "text/html",
	}, nil
}

func readHTMLBlocks(mr *MeteredReaderAt, start, count int) (*ReadOutput, error) {
	buf, _, err := readBoundedPrefix(mr, 2*1024*1024)
	if err != nil {
		return nil, err
	}
	text, _, _ := extractHTMLTextAndFacts(bytes.NewReader(buf))
	return sliceBlocksOutput(splitBlocks(text), start, count), nil
}

func findInHTML(mr *MeteredReaderAt, query string, maxHits int) ([]SearchMatch, error) {
	buf, _, err := readBoundedPrefix(mr, 2*1024*1024)
	if err != nil {
		return nil, err
	}
	text, _, _ := extractHTMLTextAndFacts(bytes.NewReader(buf))
	return searchInBlocks(splitBlocks(text), query, maxHits), nil
}

// --- CSV / TSV ---

func sampleCSV(mr *MeteredReaderAt, tsv bool, b Budget) (*Result, error) {
	buf, trunc, err := readBoundedPrefix(mr, 128*1024)
	if err != nil {
		return nil, err
	}
	cr := csv.NewReader(bytes.NewReader(buf))
	cr.FieldsPerRecord = -1
	if tsv {
		cr.Comma = '\t'
	}
	var lines []string
	rowCount := 0
	for rowCount < 25 {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
		rowCount++
		if len(rec) > 32 {
			rec = rec[:32]
		}
		lines = append(lines, strings.Join(rec, " | "))
	}
	if rowCount == 25 {
		trunc = true
	}
	return &Result{
		Method:    "csv_rows",
		Text:      strings.Join(lines, "\n"),
		Ranges:    []store.SampleRange{{Kind: "rows", Start: 1, End: rowCount}},
		Truncated: trunc,
		Facts:     map[string]any{},
		MimeType:  "text/csv",
	}, nil
}

func readCSVRows(mr *MeteredReaderAt, tsv bool, start, count int) (*ReadOutput, error) {
	r := io.NewSectionReader(mr, 0, mr.Size())
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	if tsv {
		cr.Comma = '\t'
	}
	var out []string
	row := 0
	end := start + count - 1
	hasMore := false
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
		row++
		if row < start {
			continue
		}
		if row > end {
			hasMore = true
			break
		}
		out = append(out, fmt.Sprintf("Row %d: %s", row, strings.Join(rec, " | ")))
	}
	actualEnd := start + len(out) - 1
	if len(out) == 0 {
		actualEnd = start
	}
	ro := &ReadOutput{
		Kind:      "rows",
		Content:   strings.Join(out, "\n"),
		Range:     store.SampleRange{Kind: "rows", Start: start, End: actualEnd},
		Truncated: hasMore,
	}
	if hasMore {
		ro.NextSelector = &Selector{Kind: "rows", Start: end + 1, Count: count}
	}
	return ro, nil
}

// --- Jupyter Notebook ---

func sampleNotebook(mr *MeteredReaderAt, b Budget) (*Result, error) {
	buf, trunc, err := readBoundedPrefix(mr, 512*1024)
	if err != nil {
		return nil, err
	}
	var nb struct {
		Cells []struct {
			CellType string `json:"cell_type"`
			Source   any    `json:"source"`
		} `json:"cells"`
	}
	if err := json.Unmarshal(buf, &nb); err != nil {
		return samplePlainText(mr, "ipynb", b)
	}
	var parts []string
	n := 0
	for _, cell := range nb.Cells {
		var src string
		switch v := cell.Source.(type) {
		case string:
			src = v
		case []any:
			var lines []string
			for _, l := range v {
				if s, ok := l.(string); ok {
					lines = append(lines, s)
				}
			}
			src = strings.Join(lines, "")
		}
		if strings.TrimSpace(src) == "" {
			continue
		}
		n++
		parts = append(parts, fmt.Sprintf("[%s cell %d]\n%s", cell.CellType, n, strings.TrimSpace(src)))
		if n >= 12 {
			trunc = true
			break
		}
	}
	return &Result{
		Method:    "notebook_cells",
		Text:      strings.Join(parts, "\n\n"),
		Ranges:    []store.SampleRange{{Kind: "cells", Start: 1, End: n, Total: len(nb.Cells)}},
		Truncated: trunc || n < len(nb.Cells),
		Facts:     map[string]any{},
	}, nil
}

// --- EML ---

func sampleEML(mr *MeteredReaderAt, b Budget) (*Result, error) {
	buf, trunc, err := readBoundedPrefix(mr, 256*1024)
	if err != nil {
		return nil, err
	}
	msg, err := mail.ReadMessage(bytes.NewReader(buf))
	if err != nil {
		return samplePlainText(mr, "eml", b)
	}
	subj := strings.TrimSpace(msg.Header.Get("Subject"))
	from := strings.TrimSpace(msg.Header.Get("From"))
	to := strings.TrimSpace(msg.Header.Get("To"))
	date := strings.TrimSpace(msg.Header.Get("Date"))

	bodyBytes, _ := io.ReadAll(io.LimitReader(msg.Body, 16384))
	body := strings.TrimSpace(string(bodyBytes))
	if strings.Contains(strings.ToLower(msg.Header.Get("Content-Type")), "text/html") {
		body, _, _ = extractHTMLTextAndFacts(strings.NewReader(body))
	}

	var out strings.Builder
	if subj != "" {
		fmt.Fprintf(&out, "Subject: %s\n", subj)
	}
	if from != "" {
		fmt.Fprintf(&out, "From: %s\n", from)
	}
	if to != "" {
		fmt.Fprintf(&out, "To: %s\n", to)
	}
	if date != "" {
		fmt.Fprintf(&out, "Date: %s\n", date)
	}
	out.WriteByte('\n')
	out.WriteString(body)

	facts := map[string]any{}
	if subj != "" {
		facts["title"] = subj
	}
	if from != "" {
		facts["author"] = from
	}
	return &Result{
		Method:    "eml_text",
		Text:      strings.TrimSpace(out.String()),
		Ranges:    []store.SampleRange{{Kind: "blocks", Start: 1, End: 1}},
		Truncated: trunc,
		Facts:     facts,
		MimeType:  "message/rfc822",
	}, nil
}

// --- RTF ---

func stripRTF(raw string) string {
	var out strings.Builder
	depth := 0
	skipGroupDepth := -1
	i := 0
	n := len(raw)
	for i < n {
		c := raw[i]
		if c == '{' {
			depth++
			i++
			continue
		}
		if c == '}' {
			if skipGroupDepth == depth {
				skipGroupDepth = -1
			}
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if skipGroupDepth >= 0 {
			i++
			continue
		}
		if c == '\\' {
			i++
			if i >= n {
				break
			}
			next := raw[i]
			if next == '\\' || next == '{' || next == '}' {
				out.WriteByte(next)
				i++
				continue
			}
			if next == '\'' && i+2 < n {
				// Hex escaped byte
				var v byte
				fmt.Sscanf(raw[i+1:i+3], "%02x", &v)
				if v >= 32 && v < 127 {
					out.WriteByte(v)
				}
				i += 3
				continue
			}
			if next == '*' {
				skipGroupDepth = depth
				i++
				continue
			}
			// Read control word
			start := i
			for i < n && ((raw[i] >= 'a' && raw[i] <= 'z') || (raw[i] >= 'A' && raw[i] <= 'Z')) {
				i++
			}
			word := raw[start:i]
			// Optional numeric parameter
			if i < n && (raw[i] == '-' || (raw[i] >= '0' && raw[i] <= '9')) {
				if raw[i] == '-' {
					i++
				}
				for i < n && raw[i] >= '0' && raw[i] <= '9' {
					i++
				}
			}
			if i < n && raw[i] == ' ' {
				i++
			}
			switch word {
			case "fonttbl", "colortbl", "stylesheet", "info", "pict", "object", "header", "footer":
				skipGroupDepth = depth
			case "par", "line":
				out.WriteByte('\n')
			case "tab":
				out.WriteByte('\t')
			}
			continue
		}
		if c != '\r' && c != '\n' {
			out.WriteByte(c)
		}
		i++
	}
	return strings.TrimSpace(out.String())
}

func sampleRTF(mr *MeteredReaderAt, b Budget) (*Result, error) {
	buf, trunc, err := readBoundedPrefix(mr, 512*1024)
	if err != nil {
		return nil, err
	}
	txt := stripRTF(string(buf))
	blocks := splitBlocks(txt)
	facts := map[string]any{}
	if len(blocks) > 0 && len(blocks[0]) < 160 {
		facts["title"] = blocks[0]
	}
	return &Result{
		Method:    "rtf_text",
		Text:      txt,
		Ranges:    []store.SampleRange{{Kind: "blocks", Start: 1, End: len(blocks)}},
		Truncated: trunc,
		Facts:     facts,
		MimeType:  "application/rtf",
	}, nil
}

func readRTFBlocks(mr *MeteredReaderAt, start, count int) (*ReadOutput, error) {
	buf, _, err := readBoundedPrefix(mr, 2*1024*1024)
	if err != nil {
		return nil, err
	}
	return sliceBlocksOutput(splitBlocks(stripRTF(string(buf))), start, count), nil
}

func findInRTF(mr *MeteredReaderAt, query string, maxHits int) ([]SearchMatch, error) {
	buf, _, err := readBoundedPrefix(mr, 2*1024*1024)
	if err != nil {
		return nil, err
	}
	return searchInBlocks(splitBlocks(stripRTF(string(buf))), query, maxHits), nil
}

// --- Shared Block Helpers ---

func splitBlocks(text string) []string {
	rawLines := strings.Split(text, "\n")
	var out []string
	for _, ln := range rawLines {
		t := strings.TrimSpace(ln)
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

func sliceBlocksOutput(blocks []string, start, count int) *ReadOutput {
	total := len(blocks)
	if start > total {
		return &ReadOutput{
			Kind:  "blocks",
			Range: store.SampleRange{Kind: "blocks", Start: start, End: start, Total: total},
		}
	}
	end := start + count - 1
	if end > total {
		end = total
	}
	hasMore := end < total
	ro := &ReadOutput{
		Kind:      "blocks",
		Content:   strings.Join(blocks[start-1:end], "\n\n"),
		Range:     store.SampleRange{Kind: "blocks", Start: start, End: end, Total: total},
		Truncated: hasMore,
	}
	if hasMore {
		ro.NextSelector = &Selector{Kind: "blocks", Start: end + 1, Count: count}
	}
	return ro
}

func searchInBlocks(blocks []string, query string, maxHits int) []SearchMatch {
	qLower := strings.ToLower(query)
	var hits []SearchMatch
	for i, blk := range blocks {
		if strings.Contains(strings.ToLower(blk), qLower) {
			hits = append(hits, SearchMatch{
				Locator:  fmt.Sprintf("block %d of %d", i+1, len(blocks)),
				Snippet:  makeSnippet(blk, query),
				Selector: Selector{Kind: "blocks", Start: i + 1, Count: 10},
			})
			if len(hits) >= maxHits {
				break
			}
		}
	}
	return hits
}
