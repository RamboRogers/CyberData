// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

type svgDocument struct {
	labels    []string
	facts     map[string]any
	truncated bool
}

func sampleSVG(mr *MeteredReaderAt, sniff []byte) (*Result, error) {
	doc, err := extractSVG(mr, sniff, true)
	if err != nil {
		return nil, err
	}
	res := &Result{Method: "svg_metadata", MimeType: "image/svg+xml", Facts: doc.facts, Truncated: doc.truncated}
	if len(doc.labels) > 0 {
		res.Method = "svg_labels"
		res.Text = strings.Join(doc.labels, "\n")
		res.Ranges = []store.SampleRange{{Kind: "blocks", Start: 1, End: len(doc.labels)}}
	}
	return res, nil
}

// Reuse the sniff bytes and bound expanded SVGZ separately from source reads.
// Interactive reads and searches use the same label order beyond the preview.
func extractSVG(mr *MeteredReaderAt, sniff []byte, preview bool) (*svgDocument, error) {
	limit, maxLabels := int64(8<<20), 4096
	if preview {
		limit, maxLabels = 2<<20, 128
	}
	offset := int64(len(sniff))
	var src io.Reader = io.MultiReader(bytes.NewReader(sniff), io.NewSectionReader(mr, offset, mr.Size()-offset))
	if bytes.HasPrefix(sniff, []byte{0x1f, 0x8b}) {
		gz, err := gzip.NewReader(src)
		if err != nil {
			if errors.Is(err, ErrBudgetExceeded) {
				return nil, ErrBudgetExceeded
			}
			return nil, ErrUnsupportedFile
		}
		defer gz.Close()
		src = gz
	}
	data, err := io.ReadAll(io.LimitReader(src, limit+1))
	if err != nil {
		if errors.Is(err, ErrBudgetExceeded) {
			return nil, ErrBudgetExceeded
		}
		return nil, ErrUnsupportedFile
	}
	doc := &svgDocument{facts: map[string]any{"format": "SVG"}}
	cut := int64(len(data)) > limit
	if cut {
		if !preview {
			return nil, ErrBudgetExceeded
		}
		doc.truncated = true
		data = data[:limit]
	}

	// Only interpret SVG text and a few scalar attributes. Never resolve a
	// reference, evaluate styles, or give source markup to a browser or model.
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	dec := xml.NewDecoder(bytes.NewReader(data))
	var text strings.Builder
	var root bool
	var depth, skipped, labelDepth, shapes int
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if cut && dec.InputOffset() == int64(len(data)) {
				break
			}
			return nil, ErrUnsupportedFile
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth > 128 {
				return nil, ErrBudgetExceeded
			}
			native := t.Name.Space == "" || t.Name.Space == "http://www.w3.org/2000/svg"
			name := t.Name.Local
			if depth == 1 {
				if root || !native || name != "svg" {
					return nil, ErrUnsupportedFile
				}
				root = true
				doc.dimensions(t.Attr)
			}
			if skipped != 0 {
				continue
			}
			if !native {
				skipped = depth
				continue
			}
			switch name {
			case "svg", "g", "a", "switch", "use", "image":
			case "path", "rect", "circle", "ellipse", "line", "polyline", "polygon":
				shapes++
			case "title", "desc", "text":
				if labelDepth != 0 {
					skipped = depth
					continue
				}
				labelDepth = depth
			case "tspan", "textPath":
				// Preserve words split across styled spans. An explicitly
				// positioned line of text starts a separate word.
				for _, a := range t.Attr {
					if labelDepth != 0 && (a.Name.Local == "y" || a.Name.Local == "dy") {
						text.WriteByte(' ')
						break
					}
				}
			default:
				// Includes script, style, metadata, defs and foreignObject.
				skipped = depth
				continue
			}
			for _, a := range t.Attr {
				if a.Name.Space == "" && a.Name.Local == "aria-label" {
					doc.addLabel(a.Value, "")
					break
				}
			}
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(t)) != 0 {
				return nil, ErrUnsupportedFile
			}
			if skipped == 0 && labelDepth != 0 {
				text.Write(t)
			}
		case xml.EndElement:
			if skipped == depth {
				skipped = 0
			}
			if labelDepth == depth {
				fact := ""
				if depth == 2 {
					switch t.Name.Local {
					case "title":
						fact = "title"
					case "desc":
						fact = "description"
					}
				}
				doc.addLabel(text.String(), fact)
				text.Reset()
				labelDepth = 0
			}
			depth--
		}
		if len(doc.labels) > maxLabels {
			if !preview {
				return nil, ErrBudgetExceeded
			}
			doc.labels = doc.labels[:maxLabels]
			doc.truncated = true
			break
		}
	}
	if !root {
		return nil, ErrUnsupportedFile
	}
	if !preview && doc.truncated {
		return nil, ErrBudgetExceeded
	}
	if shapes > 0 && !doc.truncated {
		doc.facts["shape_count"] = shapes
	}
	return doc, nil
}

func (doc *svgDocument) addLabel(s, fact string) {
	if len(s) > 8192 {
		doc.truncated = true
		return
	}
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return
	}
	doc.labels = append(doc.labels, s)
	if fact != "" && len(s) <= 512 && doc.facts[fact] == nil {
		doc.facts[fact] = s
	}
}

func (doc *svgDocument) dimensions(attrs []xml.Attr) {
	for _, attr := range attrs {
		if attr.Name.Space != "" || len(attr.Value) > 128 {
			continue
		}
		value := strings.TrimSpace(attr.Value)
		switch attr.Name.Local {
		case "width", "height":
			n, err := strconv.ParseFloat(strings.TrimSuffix(value, "px"), 64)
			if err == nil && n > 0 && n <= 1e9 {
				doc.facts[attr.Name.Local] = n
			}
		case "viewBox":
			// ViewBox coordinates describe user space, not pixel dimensions.
			fields := strings.Fields(strings.ReplaceAll(value, ",", " "))
			if len(fields) != 4 {
				continue
			}
			valid := true
			for i, part := range fields {
				n, err := strconv.ParseFloat(part, 64)
				if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || (i >= 2 && n <= 0) {
					valid = false
					break
				}
			}
			if valid {
				doc.facts["view_box"] = strings.Join(fields, " ")
			}
		}
	}
}
