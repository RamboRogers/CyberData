// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"os"
	"strings"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/policy"
)

func TestDocumentVariants(t *testing.T) {
	word := officeArchive(t, map[string]string{
		"word/document.xml": `<w:document><w:body><w:p><w:r><w:t>Overview</w:t></w:r></w:p><w:p><w:r><w:t>Renewal terms</w:t></w:r></w:p></w:body></w:document>`,
	})
	excel := officeArchive(t, map[string]string{
		"xl/workbook.xml":            `<workbook xmlns:r="rel"><sheets><sheet name="Contracts" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Type="test/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml":   `<worksheet><sheetData><row><c r="A1" t="inlineStr"><is><t>Overview</t></is></c></row><row><c r="A2" t="inlineStr"><is><t>Renewal terms</t></is></c></row></sheetData></worksheet>`,
	})
	slides := officeArchive(t, map[string]string{
		"ppt/presentation.xml":            `<p:presentation xmlns:r="rel"><p:sldIdLst><p:sldId r:id="rId1"/><p:sldId r:id="rId2"/></p:sldIdLst></p:presentation>`,
		"ppt/_rels/presentation.xml.rels": `<Relationships><Relationship Id="rId1" Type="test/slide" Target="slides/slide1.xml"/><Relationship Id="rId2" Type="test/slide" Target="slides/slide2.xml"/></Relationships>`,
		"ppt/slides/slide1.xml":           `<p:sld><a:p><a:t>Overview</a:t></a:p></p:sld>`,
		"ppt/slides/slide2.xml":           `<p:sld><a:p><a:t>Renewal terms</a:t></a:p></p:sld>`,
	})
	odf := officeArchive(t, map[string]string{
		"content.xml": `<office:document-content>
			<office:scripts><script><text:p>hidden</text:p></script></office:scripts>
			<office:body><text:h>Overview</text:h>
				<draw:image><office:binary-data>hidden</office:binary-data></draw:image>
				<draw:text-box><text:p>Renewal<text:s/><text:span>terms</text:span></text:p></draw:text-box>
			</office:body></office:document-content>`,
	})
	page := []byte(`<html xmlns="http://www.w3.org/1999/xhtml"><body><p>Overview</p><p>Renewal terms</p><script>hidden</script></body></html>`)

	for _, tc := range []struct {
		extensions, family, method, kind string
		data                             []byte
	}{
		{"docx dotx dotm", "document", "docx_blocks", "blocks", word},
		{"xlsx xltx xltm", "spreadsheet", "xlsx_rows", "rows", excel},
		{"pptx potx potm ppsx ppsm", "presentation", "pptx_slides", "slides", slides},
		{"odt ott odg otg", "document", "odf_blocks", "blocks", odf},
		{"ods ots", "spreadsheet", "odf_blocks", "blocks", odf},
		{"odp otp", "presentation", "odf_blocks", "blocks", odf},
		{"html xhtml", "text", "html_text", "blocks", page},
	} {
		for _, ext := range strings.Fields(tc.extensions) {
			t.Run(ext, func(t *testing.T) {
				suffix := "." + strings.ToUpper(ext)
				family := policy.DetectFileFamily(suffix, "")
				if family != tc.family {
					t.Errorf("family = %q, want %q", family, tc.family)
				}
				if kinds := SupportedSelectors(family, ext); len(kinds) != 1 || kinds[0] != tc.kind {
					t.Errorf("selectors = %v, want %q", kinds, tc.kind)
				}
				f, err := os.CreateTemp(t.TempDir(), "contract-*"+suffix)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				if _, err := f.Write(tc.data); err != nil {
					t.Fatal(err)
				}
				size := int64(len(tc.data))
				const query = "Renewal terms"
				sample, err := SampleFile(f, size, f.Name(), DefaultBudget())
				if err != nil || sample.Method != tc.method || !strings.Contains(sample.Text, query) || strings.Contains(sample.Text, "hidden") {
					t.Fatalf("sample = %+v, err = %v", sample, err)
				}
				hits, err := FindInFile(f, size, f.Name(), query, 5)
				if err != nil || len(hits) != 1 || hits[0].Selector.Kind != tc.kind || hits[0].Selector.Start != 2 {
					t.Fatalf("hits = %+v, err = %v", hits, err)
				}
				if tc.kind == "rows" && hits[0].Selector.Sheet != "Contracts" {
					t.Fatalf("sheet = %q", hits[0].Selector.Sheet)
				}
				out, err := ReadRange(f, size, f.Name(), hits[0].Selector)
				if err != nil || out.Kind != tc.kind || out.Range.Start != 2 || !strings.Contains(out.Content, query) || strings.Contains(out.Content, "Overview") {
					t.Fatalf("read = %+v, err = %v", out, err)
				}
			})
		}
	}
}
