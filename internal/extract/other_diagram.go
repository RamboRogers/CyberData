// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"compress/flate"
	"encoding/base64"
	"encoding/xml"
	"io"
	"net/url"
	"strings"

	"github.com/RamboRogers/cyberdata/internal/store"
)

// A draw.io page can contain mxGraphModel XML directly or a base64-encoded,
// raw DEFLATE stream of URL-escaped XML. Never resolve hyperlinks or styles.
func sampleDiagram(mr *MeteredReaderAt, ext string, sniff []byte) (*Result, error) {
	raw, cut, err := otherPrefix(mr, sniff, 2<<20)
	if err != nil {
		return nil, err
	}
	labels := []string{}
	add := func(s string) {
		if len(labels) >= 128 || len(s) > 8192 {
			return
		}
		if strings.Contains(s, "<") {
			s, _, _ = extractHTMLTextAndFacts(strings.NewReader(s))
		}
		s = strings.Join(strings.Fields(s), " ")
		if s != "" {
			labels = append(labels, s)
		}
	}
	remaining := int64(2 << 20)
	svg := ext == "svg"
	var parse func(io.Reader, bool) error
	parse = func(input io.Reader, inner bool) error {
		dec := xml.NewDecoder(input)
		var compressed strings.Builder
		inDiagram := false
		textDepth := 0
		for len(labels) < 128 {
			token, err := dec.Token()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				if cut && !inner {
					return nil
				}
				return ErrUnsupportedFile
			}
			switch t := token.(type) {
			case xml.StartElement:
				switch t.Name.Local {
				case "style", "script", "foreignObject", "metadata", "defs":
					if err := dec.Skip(); err != nil {
						return ErrUnsupportedFile
					}
				case "text", "title", "desc":
					textDepth++
				case "diagram":
					if inner || inDiagram {
						return ErrUnsupportedFile
					}
					inDiagram = true
					for _, attr := range t.Attr {
						if attr.Name.Local == "name" {
							add(attr.Value)
						}
					}
				case "mxGraphModel", "object", "UserObject", "mxCell":
					inDiagram = false
					for _, attr := range t.Attr {
						if attr.Name.Local == "value" || attr.Name.Local == "label" {
							add(attr.Value)
						}
					}
				}
			case xml.CharData:
				if svg && textDepth > 0 {
					add(string(t))
				} else if inDiagram {
					compressed.Write(t)
				}
			case xml.EndElement:
				switch t.Name.Local {
				case "text", "title", "desc":
					textDepth--
				case "diagram":
					inDiagram = false
					payload := strings.TrimSpace(compressed.String())
					compressed.Reset()
					if payload == "" {
						continue
					}
					stream := flate.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(payload)))
					data, err := io.ReadAll(io.LimitReader(stream, remaining+1))
					stream.Close()
					if err != nil {
						return ErrUnsupportedFile
					}
					if int64(len(data)) > remaining {
						return ErrBudgetExceeded
					}
					remaining -= int64(len(data))
					rawXML, err := url.PathUnescape(string(data))
					if err != nil {
						return ErrUnsupportedFile
					}
					if err := parse(strings.NewReader(rawXML), true); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	if err := parse(bytes.NewReader(raw), false); err != nil {
		return nil, err
	}
	if len(labels) == 0 {
		if cut {
			return nil, ErrBudgetExceeded
		}
		return nil, ErrUnsupportedFile
	}
	mime := "application/xml"
	if svg {
		mime = "image/svg+xml"
	}
	return &Result{Method: ext + "_labels", Text: strings.Join(labels, "\n"), MimeType: mime, Truncated: cut || len(labels) == 128,
		Ranges: []store.SampleRange{{Kind: "labels", Start: 1, End: len(labels)}},
	}, nil
}

func sampleTheme(mr *MeteredReaderAt) (*Result, error) {
	pkg, err := openSafeZIP(mr)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"theme/theme/theme1.xml", "theme/theme1.xml", "theme/theme.xml"} {
		if pkg.files[name] == nil {
			continue
		}
		data, err := readZIPMember(pkg, name, 512<<10)
		if err != nil {
			return nil, err
		}
		var names []string
		dec := xml.NewDecoder(bytes.NewReader(data))
		for len(names) < 16 {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			if t, ok := tok.(xml.StartElement); ok {
				switch t.Name.Local {
				case "theme", "clrScheme", "fontScheme", "fmtScheme", "latin":
					for _, a := range t.Attr {
						if (a.Name.Local == "name" || a.Name.Local == "typeface") && len(a.Value) <= 256 && strings.TrimSpace(a.Value) != "" {
							names = append(names, a.Value)
						}
					}
				}
			}
		}
		if len(names) == 0 {
			return nil, ErrUnsupportedFile
		}
		return &Result{Method: "theme_names", Text: strings.Join(names, "\n"), MimeType: "application/vnd.ms-officetheme",
			Facts: map[string]any{"title": names[0]}, Ranges: []store.SampleRange{{Kind: "theme properties", Start: 1, End: len(names)}}, Truncated: true}, nil
	}
	return nil, ErrUnsupportedFile
}
