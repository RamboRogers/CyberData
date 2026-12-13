// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"
	"strings"
	"testing"
)

func officeArchive(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, data := range entries {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func officeReader(data []byte) *MeteredReaderAt {
	return NewMeteredReaderAt(bytes.NewReader(data), int64(len(data)), DefaultMaxSourceBytes)
}

func TestOfficeLargeDirectoryAndSlideOrder(t *testing.T) {
	entries := map[string]string{
		"ppt/presentation.xml":            `<p:presentation xmlns:r="rel"><p:sldIdLst><p:sldId r:id="rId2" id="90"/><p:sldId id="80" r:id="rId1"/><p:sldId id="70" r:id="rId3"/></p:sldIdLst></p:presentation>`,
		"ppt/_rels/presentation.xml.rels": `<Relationships><Relationship Id="rId1" Type="test/slide" Target="slides/slide1.xml"/><Relationship Id="rId2" Type="test/slide" Target="slides/slide2.xml"/><Relationship Id="rId3" Type="test/slide" Target="slides/slide3.xml"/></Relationships>`,
		"ppt/slides/slide1.xml":           `<p:sld><a:p><a:t>Second</a:t></a:p></p:sld>`,
		"ppt/slides/slide2.xml":           `<p:sld><a:p><a:t>First</a:t></a:p></p:sld>`,
		"ppt/slides/slide3.xml":           `<p:sld/>`,
	}
	for i := range 600 {
		entries[fmt.Sprintf("ppt/notesSlides/note%d.xml", i)] = "<a:t>private</a:t>"
	}
	doc := officeArchive(t, entries)
	res, err := samplePPTX(officeReader(doc), DefaultBudget())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.Text, "[Slide 1]\nFirst") || !strings.Contains(res.Text, "[Slide 2]\nSecond") || strings.Contains(res.Text, "Slide 3") || strings.Contains(res.Text, "private") {
		t.Fatalf("unexpected body: %q", res.Text)
	}
	found, err := findInPPTX(officeReader(doc), "Second", 4)
	if err != nil || len(found) != 1 || found[0].Selector.Start != 2 {
		t.Fatalf("invalid slide hit: %+v %v", found, err)
	}
}

func TestOfficeFallbackAndNoFakeText(t *testing.T) {
	doc := officeArchive(t, map[string]string{
		"ppt/slides/slide10.xml": "<sld><t>Later</t></sld>",
		"ppt/slides/slide2.xml":  "<sld><t>Earlier</t></sld>",
		"ppt/presentation.xml":   "<broken>",
	})
	res, err := samplePPTX(officeReader(doc), DefaultBudget())
	if err != nil || !strings.HasPrefix(res.Text, "[Slide 1]\nEarlier") || !strings.Contains(res.Text, "Later") || res.Facts["slide_order"] != "part_number" {
		t.Fatalf("fallback: %+v %v", res, err)
	}
	empty := officeArchive(t, map[string]string{"ppt/slides/slide1.xml": "<sld></sld>"})
	res, err = samplePPTX(officeReader(empty), DefaultBudget())
	if err != nil || res.Text != "" || len(res.Ranges) != 0 {
		t.Fatalf("blank slide reported as text: %+v %v", res, err)
	}
}

func TestOfficePermissionGatedEmbeddedImages(t *testing.T) {
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 64, 64))); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"ppt", "word"} {
		t.Run(kind, func(t *testing.T) {
			part, rel, target := "ppt/slides/slide1.xml", "ppt/slides/_rels/slide1.xml.rels", "../media/page.png"
			body := `<p:sld><p:pic><a:blip r:embed="rId1"/></p:pic></p:sld>`
			sample := samplePPTX
			if kind == "word" {
				part, rel, target = "word/document.xml", "word/_rels/document.xml.rels", "media/page.png"
				body = `<w:document><w:body><w:p><w:drawing><a:blip r:embed="rId1"/></w:drawing></w:p></w:body></w:document>`
				sample = sampleDOCX
			}
			entries := map[string]string{part: body, kind + "/media/page.png": pngBytes.String(), rel: `<Relationships><Relationship Id="rId1" Target="` + target + `" Type="test/image"/></Relationships>`}
			data := officeArchive(t, entries)
			b := DefaultBudget()
			res, err := sample(officeReader(data), b)
			if err != nil || len(res.ImageJPEG) != 0 {
				t.Fatal("image decoded without permission", err)
			}
			b.RenderPDFScans = true
			res, err = sample(officeReader(data), b)
			if err != nil || !bytes.HasPrefix(res.ImageJPEG, []byte{0xff, 0xd8}) {
				t.Fatal("missing embedded preview", err)
			}
			entries[rel] = strings.Replace(entries[rel], "Target=", `TargetMode="External" Target=`, 1)
			res, err = sample(officeReader(officeArchive(t, entries)), b)
			if err != nil || len(res.ImageJPEG) != 0 {
				t.Fatal("external reference was loaded", err)
			}
		})
	}
}

func TestOfficeEncryptedAndUnsafe(t *testing.T) {
	protected := officeArchive(t, map[string]string{"ppt/presentation.xml": "<ppt/>"})
	header := bytes.Index(protected, []byte("PK\x01\x02"))
	protected[header+8] |= 1
	if _, err := samplePPTX(officeReader(protected), DefaultBudget()); !errors.Is(err, ErrEncryptedFile) {
		t.Fatal("encrypted ZIP not detected", err)
	}
	unsafe := officeArchive(t, map[string]string{"../escape.xml": "<a/>"})
	if _, err := openSafeZIP(officeReader(unsafe)); err == nil {
		t.Fatal("accepted unsafe package")
	}
}

func TestOfficeIWorkPreview(t *testing.T) {
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 32, 32))); err != nil {
		t.Fatal(err)
	}
	archive := officeArchive(t, map[string]string{"preview.jpg": data.String(), "Index/Document.iwa": "ignore"})
	b := DefaultBudget()
	meta, err := sampleIWork(officeReader(archive), b)
	if err != nil || meta.Method != "iwork_metadata" || len(meta.ImageJPEG) != 0 {
		t.Fatalf("permission: %v %v", meta, err)
	}
	b.RenderPDFScans = true
	preview, err := sampleIWork(officeReader(archive), b)
	if err != nil || preview.Method != "iwork_preview" || !bytes.HasPrefix(preview.ImageJPEG, []byte{0xff, 0xd8}) || preview.Text != "" {
		t.Fatalf("preview missing: %v", err)
	}
}

func TestOfficeZipInflationAndMemberPolicy(t *testing.T) {
	body := strings.Repeat("a", 5<<20)
	archive := officeArchive(t, map[string]string{"first": body, "second": body})
	zr, err := openSafeZIP(officeReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readZIPMember(zr, "first", maxZIPDecompBytes); err != nil {
		t.Fatal(err)
	}
	if _, err := readZIPMember(zr, "second", maxZIPDecompBytes); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatal("aggregate decompression cap missing", err)
	}
	for _, entries := range []map[string]string{
		{"word/document.xml": "safe", "WORD/DOCUMENT.XML": "collision"},
		{"bad\\path.xml": "root"},
		{"word/../../external.xml": "root"},
	} {
		if _, err := openSafeZIP(officeReader(officeArchive(t, entries))); err == nil {
			t.Fatal("invalid package was accepted")
		}
	}
}

func TestOfficeDoesNotSendDecorations(t *testing.T) {
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 32, 32))); err != nil {
		t.Fatal(err)
	}
	b := DefaultBudget()
	b.RenderPDFScans = true
	for _, body := range []string{
		`<w:p><w:t>Quarterly reporting statement and summary of results</w:t><a:blip r:embed="body"/></w:p>`,
		`<w:del><w:p><w:t>Deleted content</w:t><a:blip r:embed="body"/></w:p></w:del>`,
		`<w:p><a:blip r:link="body"/></w:p>`,
	} {
		doc := officeArchive(t, map[string]string{
			"word/document.xml":            "<doc>" + body + "</doc>",
			"word/media/embedded.png":      data.String(),
			"word/_rels/document.xml.rels": `<Relationships><Relationship Id="body" Target="media/embedded.png" Type="test/image"/></Relationships>`,
		})
		got, err := sampleDOCX(officeReader(doc), b)
		if err != nil || len(got.ImageJPEG) != 0 || strings.Contains(got.Text, "Deleted content") {
			t.Fatalf("disallowed image or text: %+v %v", got, err)
		}
	}
}

func TestOfficeODFEncryptedPayload(t *testing.T) {
	protected := officeArchive(t, map[string]string{
		"META-INF/manifest.xml": `<manifest:manifest><manifest:file-entry manifest:full-path="content.xml"><manifest:encryption-data/></manifest:file-entry></manifest:manifest>`,
		"content.xml":           "encrypted",
	})
	if _, err := sampleODF(officeReader(protected), "odt", DefaultBudget()); !errors.Is(err, ErrEncryptedFile) {
		t.Fatal("encrypted ODF treated as successful", err)
	}
}
