// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/policy"
)

func gzipSVG(t *testing.T, svg string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write([]byte(svg)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSVGLabelsAndSourceBlocks(t *testing.T) {
	const graphic = `<?xml version="1.0"?>
	<svg xmlns="http://www.w3.org/2000/svg" width="320px" height="200" viewBox="0,0,640,400" onload="hidden">
		<title>Routes &amp; stops</title><desc>Ferry map</desc>
		<defs><text>hidden</text></defs><metadata><title>hidden</title></metadata>
		<script>hidden</script><style>hidden</style>
		<foreignObject><text>hidden</text></foreignObject>
		<text xmlns="urn:foreign">hidden</text>
		<g aria-label="Waterfront">
			<path d="M0 0L10 10"/><image href="https://example.invalid/hidden"/>
			<text>Har<tspan>bor</tspan><tspan dy="12">Station</tspan></text>
			<text><textPath href="#hidden">Pier 7</textPath></text>
		</g>
	</svg>`
	for name, data := range map[string][]byte{"routes.SVG": []byte(graphic), "routes.svgz": gzipSVG(t, graphic)} {
		t.Run(name, func(t *testing.T) {
			f, err := os.CreateTemp(t.TempDir(), "graphic")
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err = f.Write(data); err != nil {
				t.Fatal(err)
			}
			size := int64(len(data))
			b := DefaultBudget()
			b.MaxSourceBytes = size
			b.ImageMetadataOnly = true // This is how the indexer requests its first pass.
			res, err := SampleFile(f, size, name, b)
			if err != nil || res.Method != "svg_labels" || res.MimeType != "image/svg+xml" || res.Truncated ||
				res.SourceBytesRead != size || len(res.ImageJPEG) != 0 ||
				res.Text != "Routes & stops\nFerry map\nWaterfront\nHarbor Station\nPier 7" {
				t.Fatalf("sample: %+v, %v", res, err)
			}
			if res.Facts["title"] != "Routes & stops" || res.Facts["description"] != "Ferry map" ||
				res.Facts["width"] != float64(320) || res.Facts["height"] != float64(200) ||
				res.Facts["view_box"] != "0 0 640 400" || res.Facts["shape_count"] != 1 {
				t.Fatal(res.Facts)
			}
			ext := strings.TrimPrefix(name, "routes")
			family := policy.DetectFileFamily(ext, "")
			if kinds := SupportedSelectors(family, ext); family != "image" || len(kinds) != 1 || kinds[0] != "blocks" {
				t.Fatal(family, kinds)
			}
			hidden, err := FindInFile(f, size, name, "hidden", 1)
			if err != nil || len(hidden) != 0 {
				t.Fatal(hidden, err)
			}
			hits, err := FindInFile(f, size, name, "harbor station", 1)
			if err != nil || len(hits) != 1 || hits[0].Selector.Start != 4 || hits[0].Selector.Kind != "blocks" {
				t.Fatal(hits, err)
			}
			sel := hits[0].Selector
			sel.Count = 1
			out, err := ReadRange(f, size, name, sel)
			if err != nil || out.Content != "Harbor Station" || out.Range.Total != 5 || out.NextSelector == nil || out.NextSelector.Start != 5 {
				t.Fatal(out, err)
			}
			if _, err = ReadRange(f, size, name, Selector{Kind: "lines"}); !errors.Is(err, ErrInvalidSelector) {
				t.Fatal("raw XML selector accepted", err)
			}
		})
	}
}

func TestSVGMetadataAndLimits(t *testing.T) {
	icon := []byte(`<svg:svg xmlns:svg="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="100%" height="NaN"><svg:path d="M1 2"/></svg:svg>`)
	res, err := sampleFixtureBytes(t, "icon.svg", icon, DefaultBudget())
	if err != nil || res.Method != "svg_metadata" || res.Text != "" || res.Facts["shape_count"] != 1 ||
		res.Facts["width"] != nil || res.Facts["height"] != nil || res.Facts["view_box"] != "0 0 24 24" {
		t.Fatalf("icon: %+v, %v", res, err)
	}
	for _, broken := range [][]byte{
		[]byte(`<html><title>Wrong document</title></html>`),
		[]byte(`<svg xmlns="urn:other"><text>Wrong namespace</text></svg>`),
		[]byte("<svg><text>broken</svg>"), []byte("<svg/><svg/>"),
		[]byte(`<!DOCTYPE svg [<!ENTITY test SYSTEM "file:///private">]><svg><text>&test;</text></svg>`),
		{0x1f, 0x8b, 0, 0},
	} {
		if _, err := sampleFixtureBytes(t, "invalid.svg", broken, DefaultBudget()); !errors.Is(err, ErrUnsupportedFile) {
			t.Fatalf("unexpected result for %q: %v", broken, err)
		}
	}
	b := DefaultBudget()
	b.MaxSourceBytes = int64(len(icon)) - 1
	if _, err = sampleFixtureBytes(t, "icon.svg", icon, b); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatal("source budget", err)
	}
	if _, err := probeOther([]byte("<svg>"+strings.Repeat("<g>", 128)), "svg", 0); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatal("nesting limit", err)
	}
	large := gzipSVG(t, "<svg><title>Start</title><!--"+strings.Repeat("x", 3<<20)+"--><text>late</text></svg>")
	res, err = sampleFixtureBytes(t, "huge.svgz", large, DefaultBudget())
	if err != nil || !res.Truncated || res.Text != "Start" {
		t.Fatal("expansion limit", res, err)
	}
}

func TestSVGFindBeyondOpeningSample(t *testing.T) {
	data := gzipSVG(t, "<svg>"+strings.Repeat("<text>Early</text>", 128)+"<text>Late evidence</text></svg>")
	f, err := os.CreateTemp(t.TempDir(), "graphic-*.svgz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.Write(data); err != nil {
		t.Fatal(err)
	}
	size := int64(len(data))
	res, err := SampleFile(f, size, f.Name(), DefaultBudget())
	if err != nil || !res.Truncated || strings.Contains(res.Text, "Late") || res.Ranges[0].End != 128 {
		t.Fatal(res, err)
	}
	hits, err := FindInFile(f, size, f.Name(), "evidence", 1)
	if err != nil || len(hits) != 1 || hits[0].Selector.Start != 129 {
		t.Fatal(hits, err)
	}
	out, err := ReadRange(f, size, f.Name(), hits[0].Selector)
	if err != nil || out.Content != "Late evidence" {
		t.Fatal(out, err)
	}
}
