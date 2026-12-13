// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/RamboRogers/cyberdata/internal/extract"
	"github.com/RamboRogers/cyberdata/internal/policy"
	"github.com/RamboRogers/cyberdata/internal/store"
)

// A goroutine deadline cannot interrupt a blocked open or stop a runaway
// parser. Use the same executable, with no database handle or model settings.
// Paths and samples travel only through private pipes, never argv or logs.
type sampleRequest struct {
	Root, RelativePath, Signature string
	Budget                        extract.Budget
	Operation                     string
	Selector                      extract.Selector
	Query                         string
	MaxHits                       int
	Pages                         map[int]string
}

type sampleResponse struct {
	Sample  *extract.Result
	Read    *extract.ReadOutput
	Matches []extract.SearchMatch
	Image   []byte
	Total   int
	Code    string
}

// Cap interactive processes independently of the background sampling pool.
var sourceSlots = make(chan struct{}, 4)

func (e *Engine) PDFPage(ctx context.Context, f *store.FileRecord, page int) ([]byte, int, error) {
	reply, err := e.source(ctx, f, sampleRequest{Operation: "pdf_page", Selector: extract.Selector{Kind: "pages", Start: page, Count: 1}})
	return reply.Image, reply.Total, err
}

func (e *Engine) ReadSource(ctx context.Context, f *store.FileRecord, sel extract.Selector) (*extract.ReadOutput, error) {
	reply, err := e.source(ctx, f, sampleRequest{Operation: "read", Selector: sel})
	return reply.Read, err
}

func (e *Engine) FindSource(ctx context.Context, f *store.FileRecord, query string, maxHits int) ([]extract.SearchMatch, error) {
	reply, err := e.source(ctx, f, sampleRequest{Operation: "find", Query: query, MaxHits: maxHits})
	return reply.Matches, err
}

func (e *Engine) source(ctx context.Context, f *store.FileRecord, req sampleRequest) (sampleResponse, error) {
	select {
	case sourceSlots <- struct{}{}:
		defer func() { <-sourceSlots }()
	default:
		return sampleResponse{}, errors.New("source readers are busy, try again shortly")
	}
	root, err := e.Store.GetRoot(ctx, f.RootID)
	if err != nil || !root.Enabled || root.RemovalPending || root.Health == "offline" {
		return sampleResponse{}, store.ErrNotFound
	}
	if f.SizeBytes <= 0 {
		return sampleResponse{}, store.ErrNotFound
	}
	if f.FileFamily == "pdf" && (req.Operation == "read" || req.Operation == "find") {
		sa, err := e.Store.GetSampleByRowID(ctx, f.FileRowID, f.FileRevision)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return sampleResponse{}, err
		}
		req.Pages = extract.IndexedTranscripts(sa)
	}
	req.Root, req.RelativePath, req.Signature = root.AbsolutePath, f.RelativePath, f.StatSignature
	reply := sampleIsolated(ctx, req)
	if ctx.Err() != nil {
		return sampleResponse{}, ctx.Err()
	}
	switch reply.Code {
	case "":
		// The file may have been removed, reindexed or excluded while parsing.
		current, err := e.Store.GetFileByID(ctx, f.FileID)
		if err != nil || current.AccessState != "available" || current.IndexState == "excluded" {
			return sampleResponse{}, store.ErrNotFound
		}
		if current.FileRevision != f.FileRevision {
			return sampleResponse{}, fmt.Errorf("%w: inspect this file again", store.ErrRevisionConflict)
		}
		return reply, nil
	case "empty_file":
		_ = e.Store.DeleteFileRevision(ctx, f.FileID, f.FileRevision)
		return sampleResponse{}, store.ErrNotFound
	case "file_changed":
		e.TriggerScan(f.RootID)
		return sampleResponse{}, fmt.Errorf("%w: file changed on disk, inspect again after the next scan", store.ErrRevisionConflict)
	case "pdf_unreadable":
		return sampleResponse{}, extract.ErrUnreadablePDF
	case "encrypted":
		return sampleResponse{}, extract.ErrEncryptedFile
	case "unsupported":
		return sampleResponse{}, extract.ErrUnsupportedFile
	case "invalid_selector":
		return sampleResponse{}, extract.ErrInvalidSelector
	case "extract_budget", "reply_too_large":
		return sampleResponse{}, extract.ErrBudgetExceeded
	case "unsafe_file", "open_failed", "stat_failed":
		return sampleResponse{}, errors.New("file unavailable, check folder access and rescan")
	case "extract_timeout":
		return sampleResponse{}, errors.New("reading the source timed out, try a smaller range or open the original file")
	case "helper_request":
		return sampleResponse{}, errors.New("request too large, shorten the query or selector")
	default:
		return sampleResponse{}, errors.New("this file could not be read, try opening the original file")
	}
}

// RunSampleHelper handles one internal request and exits. Only the parent
// can publish a result; a crash or late response cannot modify the index.
func RunSampleHelper(in io.Reader, out io.Writer) error {
	var req sampleRequest
	if err := json.NewDecoder(io.LimitReader(in, 128<<10)).Decode(&req); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(req.sample())
}

func (req sampleRequest) sample() sampleResponse {
	name := filepath.Base(req.RelativePath)
	if policy.CheckFileSafety(name, req.RelativePath) != nil {
		return sampleResponse{Code: "unsafe_file"}
	}
	fp, info, err := policy.SafeOpenFile(req.Root, req.RelativePath)
	if err != nil {
		return sampleResponse{Code: "open_failed"}
	}
	defer fp.Close()
	if info.Size() == 0 {
		return sampleResponse{Code: "empty_file"}
	}
	if _, _, sig := fileStatMeta(info); sig != req.Signature {
		return sampleResponse{Code: "file_changed"}
	}
	var reply sampleResponse
	switch req.Operation {
	case "pdf_page":
		reply.Image, reply.Total, err = extract.RenderPDFPage(fp, info.Size(), req.Selector.Start)
	case "read":
		reply.Read, err = extract.ReadWithPages(fp, info.Size(), name, req.Selector, req.Pages)
	case "find":
		reply.Matches, err = extract.FindWithPages(fp, info.Size(), name, req.Query, req.MaxHits, req.Pages)
		if reply.Matches == nil {
			reply.Matches = []extract.SearchMatch{}
		}
	case "":
		reply.Sample, err = extract.SampleFile(fp, info.Size(), name, req.Budget)
	default:
		return sampleResponse{Code: "helper_request"}
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return sampleResponse{Code: "extract_timeout"}
	case errors.Is(err, extract.ErrUnreadablePDF):
		return sampleResponse{Code: "pdf_unreadable"}
	case errors.Is(err, extract.ErrInvalidSelector):
		return sampleResponse{Code: "invalid_selector"}
	case errors.Is(err, extract.ErrEncryptedFile):
		return sampleResponse{Code: "encrypted"}
	case errors.Is(err, extract.ErrUnsupportedFile):
		return sampleResponse{Code: "unsupported"}
	case errors.Is(err, extract.ErrBudgetExceeded):
		return sampleResponse{Code: "extract_budget"}
	case err != nil:
		return sampleResponse{Code: "extract_failed"}
	}
	info, err = fp.Stat()
	if err != nil {
		return sampleResponse{Code: "stat_failed"}
	}
	if _, _, sig := fileStatMeta(info); sig != req.Signature {
		return sampleResponse{Code: "file_changed"}
	}
	return reply
}

func sampleIsolated(ctx context.Context, req sampleRequest) sampleResponse {
	exe, err := os.Executable()
	if err != nil {
		return sampleResponse{Code: "helper_unavailable"}
	}
	data, err := json.Marshal(req)
	if err != nil || len(data) > 128<<10 {
		return sampleResponse{Code: "helper_request"}
	}
	limit := 6 * time.Second
	switch strings.ToLower(filepath.Ext(req.RelativePath)) {
	case ".pdf", ".eps", ".ps", ".ai":
		limit = 55 * time.Second // includes a cold WASM compile on a new machine
	case ".jpg", ".jpeg", ".png", ".tiff", ".tif", ".gif", ".webp", ".psd", ".bmp", ".pptx", ".docx", ".pages", ".numbers", ".key":
		limit = 24 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "__sample")
	// Cancel all work in the isolated process group together.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		} else {
			return err
		}
	}
	cmd.Env = []string{"GOMAXPROCS=1", "GORACE=atexit_sleep_ms=0"}
	if base, err := os.UserCacheDir(); err == nil {
		dir := filepath.Join(base, "cyberdata", "wasm")
		if os.MkdirAll(dir, 0700) == nil {
			if info, err := os.Lstat(dir); err == nil && info.IsDir() && info.Mode().Perm()&0077 == 0 {
				cmd.Env = append(cmd.Env, "CYBERDATA_WASM_CACHE="+dir)
			}
		}
	}
	cmd.Stdin = bytes.NewReader(data)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return sampleResponse{Code: "helper_unavailable"}
	}
	if err := cmd.Start(); err != nil {
		return sampleResponse{Code: "helper_unavailable"}
	}
	const maxReply = 16 << 20
	body, readErr := io.ReadAll(io.LimitReader(pipe, maxReply+1))
	pipe.Close()
	err = cmd.Wait()
	if ctx.Err() != nil {
		return sampleResponse{Code: "extract_timeout"}
	}
	if len(body) > maxReply {
		return sampleResponse{Code: "reply_too_large"}
	}
	if err != nil {
		return sampleResponse{Code: "extract_crash"}
	}
	var reply sampleResponse
	if readErr != nil || json.Unmarshal(body, &reply) != nil {
		return sampleResponse{Code: "invalid_sample"}
	}
	if reply.Code == "" && ((req.Operation == "" && reply.Sample == nil) ||
		(req.Operation == "read" && reply.Read == nil) ||
		(req.Operation == "pdf_page" && (len(reply.Image) == 0 || reply.Total < req.Selector.Start)) ||
		(req.Operation == "find" && reply.Matches == nil)) {
		return sampleResponse{Code: "invalid_sample"}
	}
	return reply
}
