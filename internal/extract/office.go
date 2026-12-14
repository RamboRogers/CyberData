// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

const (
	// Large presentations routinely include hundreds of small notes, themes,
	// images and relationships. Only selected XML and preview parts are read.
	maxZIPMembers     = 8192
	maxZIPDecompBytes = 8 * 1024 * 1024
)

type officeZIP struct {
	files     map[string]*zip.File
	remaining int64
}

func openSafeZIP(mr *MeteredReaderAt) (*officeZIP, error) {
	zr, err := zip.NewReader(mr, mr.Size())
	if err != nil {
		return nil, err
	}
	if len(zr.File) > maxZIPMembers {
		return nil, fmt.Errorf("%w: too many package members", ErrBudgetExceeded)
	}
	pkg := &officeZIP{files: make(map[string]*zip.File, len(zr.File)), remaining: maxZIPDecompBytes}
	for _, f := range zr.File {
		if f.Flags&1 != 0 {
			return nil, ErrEncryptedFile
		}
		name := strings.TrimSuffix(f.Name, "/")
		if name == "" || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") || strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\\\x00") {
			return nil, errors.New("unsafe zip entry path")
		}
		if f.FileInfo().IsDir() {
			continue
		}
		key := strings.ToLower(name)
		if pkg.files[key] != nil {
			return nil, errors.New("duplicate zip entry")
		}
		pkg.files[key] = f
	}
	return pkg, nil
}

func readZIPMember(zr *officeZIP, name string, maxBytes int64) ([]byte, error) {
	f := zr.files[strings.ToLower(name)]
	if f == nil {
		return nil, errors.New("package member missing")
	}
	if zr.remaining <= 0 {
		return nil, ErrBudgetExceeded
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	buf, err := io.ReadAll(io.LimitReader(rc, min(maxBytes, zr.remaining)))
	zr.remaining -= int64(len(buf))
	if err == nil && uint64(len(buf)) < f.UncompressedSize64 && zr.remaining == 0 {
		err = ErrBudgetExceeded
	}
	return buf, err
}

type packageRel struct {
	ID     string `xml:"Id,attr"`
	Type   string `xml:"Type,attr"`
	Target string `xml:"Target,attr"`
	Mode   string `xml:"TargetMode,attr"`
}

type zipRels struct {
	Rels []packageRel `xml:"Relationship"`
}

func (r packageRel) localTarget(baseDir string) string {
	if r.Target == "" || strings.EqualFold(r.Mode, "External") || strings.ContainsAny(r.Target, ":\\\x00") || strings.HasPrefix(r.Target, "//") {
		return ""
	}
	if strings.HasPrefix(r.Target, "/") {
		baseDir = ""
	}
	target := path.Join(baseDir, strings.TrimPrefix(r.Target, "/"))
	if target == ".." || strings.HasPrefix(target, "../") {
		return ""
	}
	return target
}

func resolvePackageTarget(zr *officeZIP, relsPath, baseDir, typeSuffix, fallback string) string {
	data, err := readZIPMember(zr, relsPath, 256*1024)
	if err != nil {
		return fallback
	}
	var rels zipRels
	if err := xml.Unmarshal(data, &rels); err != nil {
		return fallback
	}
	for _, r := range rels.Rels {
		if strings.HasSuffix(r.Type, typeSuffix) {
			if target := r.localTarget(baseDir); target != "" {
				return target
			}
		}
	}
	return fallback
}

// Only accept a drawing explicitly embedded by a sampled body or slide.
// Never select arbitrary ZIP media, external links, notes or embedded objects.
func imageReference(el xml.StartElement) string {
	for _, a := range el.Attr {
		if (el.Name.Local == "blip" && a.Name.Local == "embed") || (el.Name.Local == "imagedata" && a.Name.Local == "id") {
			return a.Value
		}
	}
	return ""
}

func embeddedPreview(zr *officeZIP, part, id string, b Budget) []byte {
	if id == "" || !b.RenderPDFScans {
		return nil
	}
	dir := path.Dir(part)
	data, err := readZIPMember(zr, path.Join(dir, "_rels", path.Base(part)+".rels"), 512<<10)
	var rels zipRels
	if err != nil || xml.Unmarshal(data, &rels) != nil {
		return nil
	}
	for _, r := range rels.Rels {
		if r.ID != id || !strings.HasSuffix(r.Type, "/image") {
			continue
		}
		target := r.localTarget(dir)
		family, _, _ := strings.Cut(part, "/")
		if (family != "word" && family != "ppt") || !strings.HasPrefix(target, family+"/media/") {
			continue
		}
		if !isImageExt(strings.TrimPrefix(strings.ToLower(path.Ext(target)), ".")) {
			continue
		}
		if preview, err := officeJPEG(zr, target, b); err == nil {
			return preview
		}
	}
	return nil
}

func officeJPEG(zr *officeZIP, part string, b Budget) ([]byte, error) {
	f := zr.files[strings.ToLower(part)]
	if f == nil {
		return nil, ErrUnsupportedFile
	}
	if f.UncompressedSize64 > uint64(zr.remaining) {
		return nil, ErrBudgetExceeded
	}
	data, err := readZIPMember(zr, part, maxZIPDecompBytes)
	if err != nil {
		return nil, err
	}
	b.ImageMetadataOnly = false // A nested office preview is already a selected image.
	image, err := sampleImage(NewMeteredReaderAt(bytes.NewReader(data), int64(len(data)), maxZIPDecompBytes), "", b)
	if err != nil {
		return nil, err
	}
	if len(image.ImageJPEG) == 0 {
		return nil, ErrUnsupportedFile
	}
	return image.ImageJPEG, nil
}

// Modern iWork packages carry a rendered document preview. Avoid decoding
// the private IWA format or presenting a thumbnail as a numbered page.
func sampleIWork(mr *MeteredReaderAt, b Budget) (*Result, error) {
	zr, err := openSafeZIP(mr)
	if err != nil {
		return nil, err
	}
	res := &Result{Method: "iwork_metadata", Facts: map[string]any{}, Truncated: true}
	for _, name := range []string{"preview.jpg", "preview-micro.jpg", "quicklook/thumbnail.jpg", "quicklook/thumbnail.png"} {
		if zr.files[name] == nil {
			continue
		}
		res.Facts["preview_available"] = true
		if !b.RenderPDFScans {
			return res, nil
		}
		res.ImageJPEG, err = officeJPEG(zr, name, b)
		if err != nil {
			return nil, err
		}
		res.Ranges = []store.SampleRange{{Kind: "image"}}
		res.Method = "iwork_preview"
		return res, nil
	}
	return nil, ErrUnsupportedFile
}

// --- DOCX / DOCM ---

func extractDOCXBlocks(mr *MeteredReaderAt) ([]string, map[string]any, error) {
	return docxBlocks(mr, nil, Budget{})
}

func docxBlocks(mr *MeteredReaderAt, preview *[]byte, b Budget) ([]string, map[string]any, error) {
	zr, err := openSafeZIP(mr)
	if err != nil {
		return nil, nil, err
	}
	docPath := resolvePackageTarget(zr, "_rels/.rels", "", "/officeDocument", "word/document.xml")
	data, err := readZIPMember(zr, docPath, 4*1024*1024)
	if err != nil {
		return nil, nil, err
	}

	dec := xml.NewDecoder(bytes.NewReader(data))
	var blocks []string
	var imageID string
	var cur strings.Builder
	skipDepth := 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if skipDepth == 0 && imageID == "" && len(blocks) < 40 {
				imageID = imageReference(t)
			}
			switch t.Name.Local {
			case "del", "delText", "commentReference", "instrText":
				skipDepth++
			case "tab":
				if skipDepth == 0 {
					cur.WriteByte('\t')
				}
			case "br":
				if skipDepth == 0 {
					cur.WriteByte('\n')
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "del", "delText", "commentReference", "instrText":
				if skipDepth > 0 {
					skipDepth--
				}
			case "p", "tr":
				if skipDepth == 0 {
					txt := strings.TrimSpace(cur.String())
					if txt != "" {
						blocks = append(blocks, txt)
					}
					cur.Reset()
				}
			case "tc":
				if skipDepth == 0 && cur.Len() > 0 {
					cur.WriteString(" | ")
				}
			}
		case xml.CharData:
			if skipDepth == 0 {
				cur.Write(t)
			}
		}
		if len(blocks) >= 2000 {
			break
		}
	}
	facts := map[string]any{}
	if len(blocks) > 0 && len(blocks[0]) <= 160 {
		facts["title"] = blocks[0]
	}
	if preview != nil && len(strings.Join(blocks[:min(40, len(blocks))], " ")) < 32 {
		*preview = embeddedPreview(zr, docPath, imageID, b)
	}
	return blocks, facts, nil
}

func sampleDOCX(mr *MeteredReaderAt, b Budget) (*Result, error) {
	var preview []byte
	blocks, facts, err := docxBlocks(mr, &preview, b)
	if err != nil {
		return nil, err
	}
	limit := 40
	trunc := len(blocks) > limit
	if len(blocks) < limit {
		limit = len(blocks)
	}
	var ranges []store.SampleRange
	if limit > 0 {
		ranges = append(ranges, store.SampleRange{Kind: "blocks", Start: 1, End: limit, Total: len(blocks)})
	}
	if len(preview) > 0 {
		ranges = append(ranges, store.SampleRange{Kind: "image"})
	}
	return &Result{
		Method:    "docx_blocks",
		Text:      strings.Join(blocks[:limit], "\n\n"),
		ImageJPEG: preview,
		Ranges:    ranges,
		Truncated: trunc,
		Facts:     facts,
		MimeType:  "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	}, nil
}

func readDOCXBlocks(mr *MeteredReaderAt, start, count int) (*ReadOutput, error) {
	blocks, _, err := extractDOCXBlocks(mr)
	if err != nil {
		return nil, err
	}
	return sliceBlocksOutput(blocks, start, count), nil
}

func findInDOCX(mr *MeteredReaderAt, query string, maxHits int) ([]SearchMatch, error) {
	blocks, _, err := extractDOCXBlocks(mr)
	if err != nil {
		return nil, err
	}
	return searchInBlocks(blocks, query, maxHits), nil
}

// --- XLSX / XLSM ---

type xlsxSheetInfo struct {
	Name   string
	Target string
}

func parseXLSXWorkbook(zr *officeZIP) ([]xlsxSheetInfo, []string, error) {
	wbPath := resolvePackageTarget(zr, "_rels/.rels", "", "/officeDocument", "xl/workbook.xml")
	wbDir := path.Dir(wbPath)
	wbData, err := readZIPMember(zr, wbPath, 1024*1024)
	if err != nil {
		return nil, nil, err
	}
	var wb struct {
		Sheets []struct {
			Name  string `xml:"name,attr"`
			State string `xml:"state,attr"`
			RID   string `xml:"id,attr"`
		} `xml:"sheets>sheet"`
	}
	if err := xml.Unmarshal(wbData, &wb); err != nil {
		return nil, nil, err
	}

	relsMap := map[string]string{}
	if relBytes, err := readZIPMember(zr, path.Join(wbDir, "_rels", path.Base(wbPath)+".rels"), 512*1024); err == nil {
		var rels zipRels
		if xml.Unmarshal(relBytes, &rels) == nil {
			for _, r := range rels.Rels {
				relsMap[r.ID] = r.localTarget(wbDir)
			}
		}
	}

	var sheets []xlsxSheetInfo
	for _, s := range wb.Sheets {
		if strings.EqualFold(s.State, "hidden") || strings.EqualFold(s.State, "veryHidden") {
			continue
		}
		target := relsMap[s.RID]
		if target == "" {
			continue
		}
		sheets = append(sheets, xlsxSheetInfo{Name: s.Name, Target: target})
	}

	// Shared strings (bounded)
	var shared []string
	if ssBytes, err := readZIPMember(zr, path.Join(wbDir, "sharedStrings.xml"), 2*1024*1024); err == nil {
		dec := xml.NewDecoder(bytes.NewReader(ssBytes))
		inSI := false
		var cur strings.Builder
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			switch t := tok.(type) {
			case xml.StartElement:
				if t.Name.Local == "si" {
					inSI = true
					cur.Reset()
				}
			case xml.EndElement:
				if t.Name.Local == "si" {
					inSI = false
					shared = append(shared, cur.String())
					if len(shared) >= 50000 {
						break
					}
				}
			case xml.CharData:
				if inSI {
					cur.Write(t)
				}
			}
		}
	}
	return sheets, shared, nil
}

func extractXLSXSheetRows(zr *officeZIP, target string, shared []string, maxRows int) ([]string, bool, error) {
	data, err := readZIPMember(zr, target, 4*1024*1024)
	if err != nil {
		return nil, false, err
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	var rows []string
	var curRow []string
	var cellType, cellRef string
	inV, inIS := false, false
	var valBuf strings.Builder
	truncated := false

	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				curRow = curRow[:0]
			case "c":
				cellType = ""
				cellRef = ""
				for _, a := range t.Attr {
					if a.Name.Local == "t" {
						cellType = a.Value
					} else if a.Name.Local == "r" {
						cellRef = a.Value
					}
				}
				valBuf.Reset()
			case "v":
				inV = true
				valBuf.Reset()
			case "is":
				inIS = true
				valBuf.Reset()
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v":
				inV = false
			case "is":
				inIS = false
			case "c":
				if len(curRow) < 32 {
					raw := strings.TrimSpace(valBuf.String())
					if cellType == "s" {
						if idx, err := strconv.Atoi(raw); err == nil && idx >= 0 && idx < len(shared) {
							raw = shared[idx]
						}
					} else if cellType == "b" {
						if raw == "1" {
							raw = "TRUE"
						} else {
							raw = "FALSE"
						}
					}
					if raw != "" {
						if cellRef != "" {
							curRow = append(curRow, cellRef+"="+raw)
						} else {
							curRow = append(curRow, raw)
						}
					}
				}
			case "row":
				if len(curRow) > 0 {
					rows = append(rows, strings.Join(curRow, " | "))
					if maxRows > 0 && len(rows) >= maxRows {
						truncated = true
						return rows, truncated, nil
					}
				}
			}
		case xml.CharData:
			if inV || inIS {
				valBuf.Write(t)
			}
		}
	}
	return rows, truncated, nil
}

func sampleXLSX(mr *MeteredReaderAt, b Budget) (*Result, error) {
	zr, err := openSafeZIP(mr)
	if err != nil {
		return nil, err
	}
	sheets, shared, err := parseXLSXWorkbook(zr)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(sheets))
	for i, s := range sheets {
		names[i] = s.Name
	}
	facts := map[string]any{"sheet_names": names}
	if len(sheets) == 0 {
		return &Result{Method: "xlsx_rows", Facts: facts}, nil
	}
	rows, trunc, err := extractXLSXSheetRows(zr, sheets[0].Target, shared, 16)
	if err != nil {
		return nil, err
	}
	header := fmt.Sprintf("Sheets: %s\n[%s]\n", strings.Join(names, ", "), sheets[0].Name)
	return &Result{
		Method:    "xlsx_rows",
		Text:      header + strings.Join(rows, "\n"),
		Ranges:    []store.SampleRange{{Kind: "rows", Sheet: sheets[0].Name, Start: 1, End: len(rows)}},
		Truncated: trunc || len(sheets) > 1,
		Facts:     facts,
		MimeType:  "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	}, nil
}

func readXLSXRows(mr *MeteredReaderAt, sheetName string, start, count int) (*ReadOutput, error) {
	zr, err := openSafeZIP(mr)
	if err != nil {
		return nil, err
	}
	sheets, shared, err := parseXLSXWorkbook(zr)
	if err != nil || len(sheets) == 0 {
		return nil, fmt.Errorf("no readable sheets: %v", err)
	}
	chosen := sheets[0]
	if sheetName != "" {
		for _, s := range sheets {
			if strings.EqualFold(s.Name, sheetName) {
				chosen = s
				break
			}
		}
	}
	rows, _, err := extractXLSXSheetRows(zr, chosen.Target, shared, start+count+10)
	if err != nil {
		return nil, err
	}
	if start > len(rows) {
		return &ReadOutput{
			Kind:  "rows",
			Range: store.SampleRange{Kind: "rows", Sheet: chosen.Name, Start: start, End: start},
		}, nil
	}
	end := start + count - 1
	if end > len(rows) {
		end = len(rows)
	}
	hasMore := end < len(rows)
	ro := &ReadOutput{
		Kind:      "rows",
		Content:   strings.Join(rows[start-1:end], "\n"),
		Range:     store.SampleRange{Kind: "rows", Sheet: chosen.Name, Start: start, End: end},
		Truncated: hasMore,
	}
	if hasMore {
		ro.NextSelector = &Selector{Kind: "rows", Sheet: chosen.Name, Start: end + 1, Count: count}
	}
	return ro, nil
}

func findInXLSX(mr *MeteredReaderAt, query string, maxHits int) ([]SearchMatch, error) {
	zr, err := openSafeZIP(mr)
	if err != nil {
		return nil, err
	}
	sheets, shared, err := parseXLSXWorkbook(zr)
	if err != nil {
		return nil, err
	}
	qLower := strings.ToLower(query)
	var hits []SearchMatch
	for _, s := range sheets {
		rows, _, err := extractXLSXSheetRows(zr, s.Target, shared, 500)
		if err != nil {
			continue
		}
		for i, r := range rows {
			if strings.Contains(strings.ToLower(r), qLower) {
				hits = append(hits, SearchMatch{
					Locator:  fmt.Sprintf("sheet %q row %d", s.Name, i+1),
					Snippet:  makeSnippet(r, query),
					Selector: Selector{Kind: "rows", Sheet: s.Name, Start: i + 1, Count: 15},
				})
				if len(hits) >= maxHits {
					return hits, nil
				}
			}
		}
	}
	return hits, nil
}

// --- PPTX / PPTM ---

// The relationship id is namespaced. PowerPoint also writes a numeric id
// on the same element and the attributes may occur in either order.
func slideParts(zr *officeZIP) ([]string, bool, error) {
	main := resolvePackageTarget(zr, "_rels/.rels", "", "/officeDocument", "ppt/presentation.xml")
	dir := path.Dir(main)
	xmlBody, _ := readZIPMember(zr, main, 1<<20)
	relsData, _ := readZIPMember(zr, path.Join(dir, "_rels", path.Base(main)+".rels"), 1<<20)
	var rels zipRels
	var parts []string
	if xml.Unmarshal(relsData, &rels) == nil {
		targets := map[string]string{}
		for _, rel := range rels.Rels {
			target := rel.localTarget(dir)
			if strings.HasSuffix(rel.Type, "/slide") && path.Dir(target) == path.Join(dir, "slides") && strings.HasSuffix(target, ".xml") {
				targets[rel.ID] = target
			}
		}
		dec := xml.NewDecoder(bytes.NewReader(xmlBody))
		inList := false
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			switch t := tok.(type) {
			case xml.StartElement:
				if t.Name.Local == "sldIdLst" {
					inList = true
				}
				if !inList || t.Name.Local != "sldId" {
					continue
				}
				for _, attr := range t.Attr {
					if attr.Name.Local == "id" && attr.Name.Space != "" {
						parts = append(parts, targets[attr.Value])
						break
					}
				}
			case xml.EndElement:
				if t.Name.Local == "sldIdLst" {
					inList = false
				}
			}
		}
		if len(parts) > 0 {
			return parts, false, nil
		}
	}
	// Damaged exports may still contain normal numbered slide XML. Keep
	// recovery deterministic and clearly label that order as inferred.
	type numbered struct {
		index int
		name  string
	}
	var fallbacks []numbered
	for name := range zr.files {
		if !strings.HasPrefix(name, "ppt/slides/slide") || !strings.HasSuffix(name, ".xml") {
			continue
		}
		index, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, "ppt/slides/slide"), ".xml"))
		if err == nil && index > 0 {
			fallbacks = append(fallbacks, numbered{index, name})
		}
	}
	sort.Slice(fallbacks, func(i, j int) bool {
		if fallbacks[i].index == fallbacks[j].index {
			return fallbacks[i].name < fallbacks[j].name
		}
		return fallbacks[i].index < fallbacks[j].index
	})
	for _, f := range fallbacks {
		parts = append(parts, f.name)
	}
	if len(parts) == 0 {
		return nil, false, errors.New("no readable slides in presentation")
	}
	return parts, true, nil
}

type presentation struct {
	zr        *officeZIP
	parts     []string
	recovered bool
}

func openPresentation(mr *MeteredReaderAt) (presentation, error) {
	zr, err := openSafeZIP(mr)
	if err != nil {
		return presentation{}, err
	}
	parts, fallback, err := slideParts(zr)
	return presentation{zr, parts, fallback}, err
}

func (p presentation) slide(index int) (string, string, error) {
	data, err := readZIPMember(p.zr, p.parts[index], 1<<20)
	if err != nil {
		return "", "", err
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	var out strings.Builder
	var imageID string
	inText := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if out.Len() == 0 && imageID == "" {
				return "", "", err
			}
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if imageID == "" {
				imageID = imageReference(t)
			}
			if t.Name.Local == "t" {
				inText = true
			}
		case xml.EndElement:
			if t.Name.Local == "t" {
				inText = false
				out.WriteByte(' ')
			} else if t.Name.Local == "p" {
				out.WriteByte('\n')
			}
		case xml.CharData:
			if inText {
				out.Write(t)
			}
		}
	}
	return strings.TrimSpace(out.String()), imageID, nil
}

func samplePPTX(mr *MeteredReaderAt, b Budget) (*Result, error) {
	p, err := openPresentation(mr)
	if err != nil {
		return nil, err
	}
	limit := min(5, len(p.parts))
	res := &Result{
		Method: "pptx_slides", Truncated: len(p.parts) > limit,
		Facts:    map[string]any{"slide_count": len(p.parts)},
		MimeType: "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	}
	if p.recovered {
		res.Facts["slide_order"] = "part_number"
	}
	var blocks []string
	var imageID string
	var imageIndex int
	var lastErr error
	for i := range limit {
		text, id, err := p.slide(i)
		if err != nil {
			lastErr = err
			res.Truncated = true
			continue
		}
		if imageID == "" && id != "" {
			imageID, imageIndex = id, i
		}
		if text == "" {
			continue
		}
		blocks = append(blocks, fmt.Sprintf("[Slide %d]\n%s", i+1, text))
		res.Ranges = append(res.Ranges, store.SampleRange{Kind: "slides", Start: i + 1, End: i + 1, Total: len(p.parts)})
	}
	res.Text = strings.Join(blocks, "\n\n")
	if imageID != "" && len(res.Text) < 32 {
		res.ImageJPEG = embeddedPreview(p.zr, p.parts[imageIndex], imageID, b)
		if len(res.ImageJPEG) > 0 {
			res.Facts["image_slide"] = imageIndex + 1
			if len(res.Ranges) == 0 || res.Ranges[0].Start != imageIndex+1 {
				res.Ranges = append(res.Ranges, store.SampleRange{Kind: "slides", Start: imageIndex + 1, End: imageIndex + 1, Total: len(p.parts)})
			}
		}
	}
	if len(res.Ranges) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return res, nil
}

func readPPTXSlides(mr *MeteredReaderAt, start, count int) (*ReadOutput, error) {
	p, err := openPresentation(mr)
	if err != nil {
		return nil, err
	}
	total := len(p.parts)
	out := &ReadOutput{Kind: "slides", Range: store.SampleRange{Kind: "slides", Start: start, End: start, Total: total}}
	if p.recovered {
		out.Warnings = []string{"Presentation metadata is incomplete. Order inferred from slide part numbers."}
	}
	if start > total {
		return out, nil
	}
	end := min(total, start+count-1)
	var blocks []string
	for i := start; i <= end; i++ {
		text, _, err := p.slide(i - 1)
		if err != nil {
			if errors.Is(err, ErrBudgetExceeded) {
				return nil, err
			}
			out.Warnings = append(out.Warnings, fmt.Sprintf("Slide %d could not be read.", i))
			continue
		}
		if text == "" {
			text = "(No text layer)"
		}
		blocks = append(blocks, fmt.Sprintf("[Slide %d]\n%s", i, text))
	}
	out.Content = strings.Join(blocks, "\n\n")
	out.Range.End = end
	if end < total {
		out.Truncated = true
		out.NextSelector = &Selector{Kind: "slides", Start: end + 1, Count: count}
	}
	return out, nil
}

func findInPPTX(mr *MeteredReaderAt, query string, maxHits int) ([]SearchMatch, error) {
	p, err := openPresentation(mr)
	if err != nil {
		return nil, err
	}
	qLower := strings.ToLower(query)
	var hits []SearchMatch
	for i := range p.parts {
		text, _, err := p.slide(i)
		if errors.Is(err, ErrBudgetExceeded) {
			return nil, err
		}
		if err != nil || !strings.Contains(strings.ToLower(text), qLower) {
			continue
		}
		hits = append(hits, SearchMatch{Locator: fmt.Sprintf("slide %d of %d", i+1, len(p.parts)), Snippet: makeSnippet(text, query), Selector: Selector{Kind: "slides", Start: i + 1, Count: 2}})
		if len(hits) >= maxHits {
			break
		}
	}
	return hits, nil
}

// --- ODF (ODT/ODS/ODP) & EPUB ---

func extractODFBlocks(mr *MeteredReaderAt) ([]string, error) {
	zr, err := openSafeZIP(mr)
	if err != nil {
		return nil, err
	}
	// ODF encryption is recorded in the manifest rather than ZIP flags.
	if zr.files["meta-inf/manifest.xml"] != nil {
		body, err := readZIPMember(zr, "META-INF/manifest.xml", 1<<20)
		if err != nil {
			return nil, err
		}
		manifest := xml.NewDecoder(bytes.NewReader(body))
		isContent := false
		for {
			token, err := manifest.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, err
			}
			if el, ok := token.(xml.StartElement); ok {
				if el.Name.Local == "file-entry" {
					isContent = false
					for _, a := range el.Attr {
						if a.Name.Local == "full-path" && a.Value == "content.xml" {
							isContent = true
						}
					}
				} else if isContent && el.Name.Local == "encryption-data" {
					return nil, ErrEncryptedFile
				}
			}
		}
	}
	data, err := readZIPMember(zr, "content.xml", 4*1024*1024)
	if err != nil {
		return nil, err
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	var blocks []string
	var cur strings.Builder
	// Drawings and templates may include scripts or base64 images between
	// paragraphs. Only collect text inside a heading or paragraph, including
	// spans in shapes, slides and table cells.
	inText := false
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "binary-data", "scripts", "script", "automatic-styles":
				if err := dec.Skip(); err != nil {
					return blocks, nil
				}
			case "p", "h":
				inText = true
			case "s", "tab", "line-break":
				if inText {
					cur.WriteByte(' ')
				}
			}
		case xml.EndElement:
			if t.Name.Local == "p" || t.Name.Local == "h" {
				if s := strings.TrimSpace(cur.String()); s != "" {
					blocks = append(blocks, s)
				}
				cur.Reset()
				inText = false
			}
		case xml.CharData:
			if inText {
				cur.Write(t)
			}
		}
	}
	return blocks, nil
}

func sampleODF(mr *MeteredReaderAt, ext string, b Budget) (*Result, error) {
	blocks, err := extractODFBlocks(mr)
	if err != nil {
		return nil, err
	}
	limit := 40
	trunc := len(blocks) > limit
	if len(blocks) < limit {
		limit = len(blocks)
	}
	facts := map[string]any{}
	if len(blocks) > 0 && len(blocks[0]) <= 160 {
		facts["title"] = blocks[0]
	}
	return &Result{
		Method:    "odf_blocks",
		Text:      strings.Join(blocks[:limit], "\n\n"),
		Ranges:    []store.SampleRange{{Kind: "blocks", Start: 1, End: limit, Total: len(blocks)}},
		Truncated: trunc,
		Facts:     facts,
	}, nil
}

func readODFBlocks(mr *MeteredReaderAt, ext string, start, count int) (*ReadOutput, error) {
	blocks, err := extractODFBlocks(mr)
	if err != nil {
		return nil, err
	}
	return sliceBlocksOutput(blocks, start, count), nil
}

func sampleEPUB(mr *MeteredReaderAt, b Budget) (*Result, error) {
	zr, err := openSafeZIP(mr)
	if err != nil {
		return nil, err
	}
	contBytes, err := readZIPMember(zr, "META-INF/container.xml", 128*1024)
	if err != nil {
		return nil, err
	}
	var container struct {
		Rootfiles []struct {
			FullPath string `xml:"full-path,attr"`
		} `xml:"rootfiles>rootfile"`
	}
	if err := xml.Unmarshal(contBytes, &container); err != nil || len(container.Rootfiles) == 0 {
		return nil, errors.New("invalid epub container")
	}
	opfPath := container.Rootfiles[0].FullPath
	opfDir := path.Dir(opfPath)
	opfBytes, err := readZIPMember(zr, opfPath, 512*1024)
	if err != nil {
		return nil, err
	}
	var opf struct {
		Title    string `xml:"metadata>title"`
		Creator  string `xml:"metadata>creator"`
		Manifest []struct {
			ID   string `xml:"id,attr"`
			Href string `xml:"href,attr"`
		} `xml:"manifest>item"`
		Spine []struct {
			IDRef string `xml:"idref,attr"`
		} `xml:"spine>itemref"`
	}
	_ = xml.Unmarshal(opfBytes, &opf)
	hrefByID := map[string]string{}
	for _, m := range opf.Manifest {
		hrefByID[m.ID] = m.Href
	}

	var parts []string
	chapters := 0
	for _, sp := range opf.Spine {
		href := hrefByID[sp.IDRef]
		if href == "" {
			continue
		}
		target := href
		if opfDir != "." && opfDir != "" {
			target = path.Clean(opfDir + "/" + href)
		}
		chBytes, err := readZIPMember(zr, target, 512*1024)
		if err != nil {
			continue
		}
		txt, _, _ := extractHTMLTextAndFacts(bytes.NewReader(chBytes))
		if txt != "" {
			chapters++
			parts = append(parts, txt)
			if chapters >= 2 {
				break
			}
		}
	}
	facts := map[string]any{}
	if opf.Title != "" {
		facts["title"] = strings.TrimSpace(opf.Title)
	}
	if opf.Creator != "" {
		facts["author"] = strings.TrimSpace(opf.Creator)
	}
	return &Result{
		Method:    "epub_chapters",
		Text:      strings.Join(parts, "\n\n"),
		Ranges:    []store.SampleRange{{Kind: "chapters", Start: 1, End: chapters, Total: len(opf.Spine)}},
		Truncated: len(opf.Spine) > chapters,
		Facts:     facts,
		MimeType:  "application/epub+zip",
	}, nil
}

// --- Legacy .doc (safe bounded printable UTF-16LE / ASCII run scanner) ---

func extractLegacyDocBlocks(mr *MeteredReaderAt) ([]string, error) {
	var magic [8]byte
	if n, _ := mr.ReadAt(magic[:], 0); n == len(magic) && magic == [8]byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1} {
		if err := checkOLEEncryption(mr); err != nil {
			return nil, err
		}
	}
	buf, _, err := readBoundedPrefix(mr, 1024*1024)
	if err != nil {
		return nil, err
	}
	// Check if it's actually a ZIP (misnamed docx) or RTF
	if bytes.HasPrefix(buf, []byte("PK\x03\x04")) {
		blocks, _, err := extractDOCXBlocks(mr)
		return blocks, err
	}
	if bytes.HasPrefix(buf, []byte("{\\rtf")) {
		return splitBlocks(stripRTF(string(buf))), nil
	}

	// Scan UTF-16LE runs (Word 97-2003 text storage) and fall back to ASCII runs.
	var runs []string
	var cur []uint16
	flushU16 := func() {
		if len(cur) >= 16 {
			s := strings.TrimSpace(string(utf16.Decode(cur)))
			if isReadableProse(s) {
				runs = append(runs, s)
			}
		}
		cur = cur[:0]
	}
	for i := 0; i+1 < len(buf); i += 2 {
		u := uint16(buf[i]) | uint16(buf[i+1])<<8
		if (u >= 32 && u <= 126) || u == '\r' || u == '\n' || u == '\t' || (u >= 0x00A0 && u <= 0x024F) {
			if u == '\r' {
				u = '\n'
			}
			cur = append(cur, u)
		} else {
			flushU16()
		}
	}
	flushU16()

	if len(runs) == 0 {
		// ASCII prose fallback
		var ab strings.Builder
		flushASCII := func() {
			if ab.Len() >= 24 {
				s := strings.TrimSpace(ab.String())
				if isReadableProse(s) {
					runs = append(runs, s)
				}
			}
			ab.Reset()
		}
		for _, c := range buf {
			if (c >= 32 && c <= 126) || c == '\n' || c == '\r' || c == '\t' {
				if c == '\r' {
					c = '\n'
				}
				ab.WriteByte(c)
			} else {
				flushASCII()
			}
		}
		flushASCII()
	}

	if len(runs) == 0 {
		return nil, ErrUnsupportedFile
	}
	return splitBlocks(strings.Join(runs, "\n")), nil
}

func isReadableProse(s string) bool {
	letters := 0
	spaces := 0
	for _, r := range s {
		if unicode.IsLetter(r) {
			letters++
		} else if unicode.IsSpace(r) {
			spaces++
		}
	}
	if letters < 12 || spaces < 2 {
		return false
	}
	// Reject OLE header boilerplate
	if strings.Contains(s, "Root Entry") || strings.Contains(s, "WordDocument") || strings.Contains(s, "Microsoft Word") && len(s) < 60 {
		return false
	}
	return float64(letters)/float64(len(s)) >= 0.45
}

func sampleLegacyDoc(mr *MeteredReaderAt, b Budget) (*Result, error) {
	blocks, err := extractLegacyDocBlocks(mr)
	if err != nil {
		return nil, err
	}
	limit := 30
	trunc := len(blocks) > limit
	if len(blocks) < limit {
		limit = len(blocks)
	}
	facts := map[string]any{}
	if len(blocks) > 0 && len(blocks[0]) <= 140 {
		facts["title"] = blocks[0]
	}
	return &Result{
		Method:    "legacy_doc_text",
		Text:      strings.Join(blocks[:limit], "\n\n"),
		Ranges:    []store.SampleRange{{Kind: "blocks", Start: 1, End: limit, Total: len(blocks)}},
		Truncated: trunc,
		Facts:     facts,
		MimeType:  "application/msword",
	}, nil
}

func readLegacyDocBlocks(mr *MeteredReaderAt, start, count int) (*ReadOutput, error) {
	blocks, err := extractLegacyDocBlocks(mr)
	if err != nil {
		return nil, err
	}
	return sliceBlocksOutput(blocks, start, count), nil
}

func findInLegacyDoc(mr *MeteredReaderAt, query string, maxHits int) ([]SearchMatch, error) {
	blocks, err := extractLegacyDocBlocks(mr)
	if err != nil {
		return nil, err
	}
	return searchInBlocks(blocks, query, maxHits), nil
}
