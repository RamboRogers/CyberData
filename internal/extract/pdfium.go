// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/klippa-app/go-pdfium"
	pdferr "github.com/klippa-app/go-pdfium/errors"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
)

// The same renderer is embedded in every build. The isolated process supplies
// a metered file descriptor. The WASM guest has no filesystem mounts.
func PDFReaderAvailable() bool { return true }

// PDFium reports a generic I/O or format error when its reader runs out of
// budget. Remember that condition explicitly, even if it returns a blank page.
type pdfSource struct {
	*io.SectionReader
	exhausted bool
}

func (s *pdfSource) Read(b []byte) (int, error) {
	n, err := s.SectionReader.Read(b)
	if errors.Is(err, ErrBudgetExceeded) {
		s.exhausted = true
	}
	return n, err
}

func pdfPages(mr *MeteredReaderAt, start, count, sparseLimit, imagePage int) (*PDFDocument, error) {
	if start < 1 || count < 1 || count > 150 || start > 1_000_000 {
		return nil, ErrInvalidSelector
	}
	if mr.Size() <= 0 {
		return nil, ErrUnsupportedFile
	}
	if mr.limit-mr.BytesRead() < 256 {
		return nil, ErrBudgetExceeded
	}
	config := pdfRuntimeConfig().WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling).WithMemoryLimitPages(4096)
	pool, err := webassembly.Init(webassembly.Config{
		MaxTotal: 1, RuntimeConfig: config, FSConfig: wazero.NewFSConfig(),
		Stdout: io.Discard, Stderr: io.Discard,
	})
	if err != nil {
		return nil, ErrUnreadablePDF
	}
	defer pool.Close()
	engine, err := pool.GetInstance(5 * time.Second)
	if err != nil {
		return nil, ErrUnreadablePDF
	}
	defer engine.Close()
	source := &pdfSource{SectionReader: io.NewSectionReader(mr, 0, mr.Size())}
	doc, err := engine.OpenDocument(&requests.OpenDocument{FileReader: source, FileReaderSize: mr.Size()})
	if err != nil {
		if source.exhausted {
			return nil, ErrBudgetExceeded
		}
		if errors.Is(err, pdferr.ErrPassword) || errors.Is(err, pdferr.ErrSecurity) {
			return nil, ErrEncryptedFile
		}
		return nil, ErrUnreadablePDF
	}
	defer engine.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: doc.Document})
	security, err := engine.FPDF_GetSecurityHandlerRevision(&requests.FPDF_GetSecurityHandlerRevision{Document: doc.Document})
	if err != nil {
		return nil, ErrUnreadablePDF
	}
	if security.SecurityHandlerRevision >= 0 {
		return nil, ErrEncryptedFile
	}
	pages, err := engine.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: doc.Document})
	if source.exhausted {
		return nil, ErrBudgetExceeded
	}
	if err != nil || pages.PageCount < 1 {
		return nil, ErrUnreadablePDF
	}
	result := &PDFDocument{Total: pages.PageCount}
	for i := start; i < start+count && i <= result.Total; i++ {
		page := requests.Page{ByIndex: &requests.PageByIndex{Document: doc.Document, Index: i - 1}}
		out := PDFPage{Number: i, Method: "text"}
		text, err := engine.GetPageText(&requests.GetPageText{Page: page})
		if err == nil {
			out.Text = strings.TrimSpace(strings.ReplaceAll(text.Text, "\r\n", "\n"))
			if len(out.Text) > 32<<10 {
				n := 32 << 10
				for n > 0 && !utf8.RuneStart(out.Text[n]) {
					n--
				}
				out.Text = out.Text[:n]
				out.Truncated = true
			}
		}
		if sparsePDFText(out.Text) {
			out.Method = "scan"
		}
		explicit := imagePage == i
		if explicit || (out.Method == "scan" && sparseLimit > 0) {
			if !explicit {
				sparseLimit--
			}
			data, blank, renderErr := renderPDFImage(engine, page)
			switch {
			case renderErr != nil:
				if explicit || out.Text == "" {
					out.Method = "failed"
				}
			case blank && !explicit:
				out.Method = "empty"
			default:
				out.Image = data
			}
		}
		if source.exhausted {
			if len(result.Pages) == 0 || imagePage != 0 {
				return nil, ErrBudgetExceeded
			}
			break
		}
		if err != nil && len(out.Image) == 0 {
			out.Method = "failed"
		}
		result.Pages = append(result.Pages, out)
	}
	return result, nil
}

func sparsePDFText(s string) bool {
	letters, bad := 0, 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			letters++
		}
		if r == utf8.RuneError || unicode.Is(unicode.Co, r) || unicode.IsControl(r) && !unicode.IsSpace(r) {
			bad++
		}
	}
	return letters < 24 || bad > 0 && bad*10 >= letters
}

func renderPDFImage(engine pdfium.Pdfium, page requests.Page) ([]byte, bool, error) {
	// PDFium rasterizes directly at the requested resolution. Compositing,
	// resizing and JPEG encoding remain inside Go.
	const side = 1280
	render, err := engine.RenderPageInPixels(&requests.RenderPageInPixels{Page: page, Width: side, Height: side})
	if err != nil {
		return nil, false, err
	}
	defer render.Cleanup()
	img := render.Result.RenderedImage
	if img == nil || img.Bounds().Dx() < 1 || img.Bounds().Dy() < 1 || img.Bounds().Dx() > side+1 || img.Bounds().Dy() > side+1 {
		return nil, false, ErrUnreadablePDF
	}
	dst := downscaleImage(img, side)
	blank := whitePage(dst)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 85}); err != nil {
		return nil, false, err
	}
	if buf.Len() > 2<<20 {
		return nil, false, ErrBudgetExceeded
	}
	return buf.Bytes(), blank, nil
}

func whitePage(img *image.RGBA) bool {
	for y := 0; y < img.Rect.Dy(); y++ {
		row := img.Pix[y*img.Stride:][:4*img.Rect.Dx()]
		for i := 0; i < len(row); i += 4 {
			if row[i] != 255 || row[i+1] != 255 || row[i+2] != 255 {
				return false
			}
		}
	}
	return true
}

func RenderPDFPage(f *os.File, size int64, page int) ([]byte, int, error) {
	result, err := pdfPages(NewMeteredReaderAt(f, size, 16<<20), page, 1, 0, page)
	if err != nil {
		return nil, 0, err
	}
	if len(result.Pages) == 0 {
		return nil, 0, ErrInvalidSelector
	}
	if len(result.Pages[0].Image) == 0 {
		return nil, 0, ErrUnreadablePDF
	}
	return result.Pages[0].Image, result.Total, nil
}
