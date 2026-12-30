// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/extract"
	"github.com/RamboRogers/cyberdata/v2/internal/indexer"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/policy"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

type Service struct {
	Store      *store.Store
	Models     *models.Client
	Engine     *indexer.Engine
	Config     *config.Config
	Searcher   store.VectorSearcher
	BinaryPath string
}

func New(st *store.Store, mc *models.Client, eng *indexer.Engine, cfg *config.Config) *Service {
	binPath, _ := os.Executable()
	if abs, err := filepath.Abs(binPath); err == nil {
		binPath = abs
	}
	return &Service{
		Store:      st,
		Models:     mc,
		Engine:     eng,
		Config:     cfg,
		Searcher:   store.ExactCosineSearcher{},
		BinaryPath: binPath,
	}
}

// BootstrapFromConfig imports initial YAML profiles, schedule, and roots once when DB is fresh.
// After initialization, SQLite's versioned settings are authoritative.
func (s *Service) BootstrapFromConfig(ctx context.Context) error {
	settings, err := s.Store.GetSettings(ctx)
	if err != nil {
		return err
	}
	// Only bootstrap if config_revision == 1 and no profiles/roots exist yet
	profiles, _ := s.Store.ListModelProfiles(ctx)
	roots, _ := s.Store.ListRoots(ctx, true)
	if settings.ConfigRevision > 1 || len(profiles) > 0 || len(roots) > 0 {
		return nil
	}

	// Validate the access policy and models before the first write advances config_revision.
	// A typo in the bootstrap file can then be corrected and retried.
	for i, root := range s.Config.Roots {
		seen := make(map[string]bool)
		for j, path := range root.ExcludeSubfolders {
			rel := filepath.ToSlash(path)
			if err := policy.ValidateRelativeSubfolder(rel); err != nil {
				return fmt.Errorf("roots[%d].exclude_subfolders[%d]: %w", i, j, err)
			}
			if seen[rel] {
				return fmt.Errorf("roots[%d].exclude_subfolders[%d]: duplicate exclusion", i, j)
			}
			seen[rel] = true
		}
	}
	initial, err := bootstrapModels(s.Config.Models)
	if err != nil {
		return err
	}
	if s.Config.Scan.DailyAt != "" && s.Config.Scan.Timezone != "" {
		if err := s.Store.SetSchedule(ctx, s.Config.Scan.DailyAt, s.Config.Scan.Timezone, "bootstrap"); err != nil {
			return fmt.Errorf("scan schedule: %w", err)
		}
	}

	var selected []int64
	for _, model := range initial {
		p, err := s.Store.AddModelProfile(ctx, 0, model.profile, model.placement, "bootstrap")
		if err != nil {
			return fmt.Errorf("add %s profile %q: %w", model.profile.Role, model.profile.ProfileID, err)
		}
		if model.placement != "saved" {
			selected = append(selected, p.ProfileRowID)
		}
	}

	for _, rc := range s.Config.Roots {
		if rc.Path == "" {
			continue
		}
		r, err := s.Store.AddRoot(ctx, rc.ID, rc.Path, rc.Label, "", "bootstrap", rc.ExcludeSubfolders...)
		if err != nil {
			if len(rc.ExcludeSubfolders) != 0 {
				return fmt.Errorf("initialize folder %q with exclusions: %w", rc.ID, err)
			}
			continue
		}
		if rc.NamesOnly {
			_ = s.Store.SetCurationOverride(ctx, r.RootID, "", true, "bootstrap")
		}
		payload := "names_metadata"
		if rc.AllowContent && !rc.NamesOnly {
			payload = "selected_content"
		}
		for _, id := range selected {
			if err := s.Store.SetRootModelGrant(ctx, r.RootID, id, payload, "bootstrap"); err != nil {
				return err
			}
		}
	}
	return nil
}

// --- Search ---

type SearchRequest struct {
	Query          string   `json:"query"`
	Mode           string   `json:"mode,omitempty"` // "hybrid" (default, vector-first) | "semantic" | "keyword"
	RootID         string   `json:"root_id,omitempty"`
	AllowedRoots   []string `json:"-"`
	FileFamily     string   `json:"file_family,omitempty"`
	Extension      string   `json:"extension,omitempty"`
	ModifiedAfter  string   `json:"modified_after,omitempty"`
	ModifiedBefore string   `json:"modified_before,omitempty"`
	Limit          int      `json:"limit,omitempty"`
	Cursor         string   `json:"cursor,omitempty"`
}

type SearchCard struct {
	FileID              string              `json:"file_id"`
	FileRevision        int64               `json:"file_revision"`
	RootID              string              `json:"root_id"`
	RootLabel           string              `json:"root_label"`
	AbsolutePath        string              `json:"absolute_path"`
	RelativePath        string              `json:"relative_path"`
	Filename            string              `json:"filename"`
	Extension           string              `json:"extension,omitempty"`
	MimeType            string              `json:"mime_type,omitempty"`
	FileFamily          string              `json:"file_family"`
	SizeBytes           int64               `json:"size_bytes"`
	FirstSeenAt         string              `json:"first_seen_at"`
	ModifiedAt          string              `json:"modified_at"`
	IndexedAt           string              `json:"indexed_at,omitempty"`
	ContentSummary      string              `json:"content_summary,omitempty"`
	Title               string              `json:"title,omitempty"`
	Keywords            []string            `json:"keywords,omitempty"`
	Topics              []string            `json:"topics,omitempty"`
	IndexState          string              `json:"index_state"`
	SampleMethod        string              `json:"sample_method,omitempty"`
	SampleRange         []store.SampleRange `json:"sample_range,omitempty"`
	SampleTruncated     bool                `json:"sample_truncated,omitempty"`
	CoverageLabel       string              `json:"coverage_label"`
	SummaryModel        string              `json:"summary_model,omitempty"`
	EmbeddingGeneration *int64              `json:"embedding_generation,omitempty"`
	Rank                int                 `json:"rank"`
	SemanticScore       *float64            `json:"semantic_score,omitempty"`
	FilenameScore       *float64            `json:"filename_score,omitempty"`
	SummaryScore        *float64            `json:"summary_score,omitempty"`
	MatchReasons        []string            `json:"match_reasons"`
	MatchedExcerpt      string              `json:"matched_excerpt,omitempty"`
}

type SearchResponse struct {
	Query             string       `json:"query"`
	RequestedMode     string       `json:"requested_mode"`
	EffectiveMode     string       `json:"effective_mode"`
	DegradationReason string       `json:"degradation_reason,omitempty"`
	TotalCandidates   int          `json:"total_candidates"`
	LatencyMs         int64        `json:"latency_ms"`
	Results           []SearchCard `json:"results"`
	NextCursor        string       `json:"next_cursor,omitempty"`
}

type cursorPayload struct {
	Offset int    `json:"o"`
	Query  string `json:"q"`
	Mode   string `json:"m"`
	GenID  int64  `json:"g"`
}

func (s *Service) SearchFiles(ctx context.Context, req SearchRequest) (*SearchResponse, error) {
	start := time.Now()
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "hybrid"
	}
	if mode != "hybrid" && mode != "semantic" && mode != "keyword" {
		return nil, fmt.Errorf("invalid search mode %q (use hybrid, semantic, or keyword)", mode)
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 15
	}
	if limit > 50 {
		limit = 50
	}

	filter := store.SearchFilter{
		AllowedRoots: req.AllowedRoots,
		RootID:       req.RootID,
		FileFamily:   req.FileFamily,
		Extension:    req.Extension,
	}
	if req.ModifiedAfter != "" {
		if t, err := time.Parse(time.RFC3339, req.ModifiedAfter); err == nil {
			ms := t.UTC().UnixMilli()
			filter.ModifiedAfter = &ms
		}
	}
	if req.ModifiedBefore != "" {
		if t, err := time.Parse(time.RFC3339, req.ModifiedBefore); err == nil {
			ms := t.UTC().UnixMilli()
			filter.ModifiedBefore = &ms
		}
	}

	query := strings.TrimSpace(req.Query)
	effectiveMode, degradation := mode, ""
	var semHits []store.SemanticHit
	var lexHits []store.LexicalHit
	var servingGen *store.EmbeddingGeneration
	if query != "" && mode != "keyword" {
		var err error
		semHits, servingGen, degradation, err = s.semanticSearch(ctx, query, filter)
		if err != nil {
			if mode == "semantic" {
				return nil, err
			}
			effectiveMode = "keyword"
			degradation = "Showing keyword matches. " + err.Error()
		}
	} else {
		servingGen, _ = s.Store.ActiveGeneration(ctx)
	}
	// Cursor and card provenance must use the generation that answered the
	// query, including when it was a fallback with different dimensions.
	var genIDPtr *int64
	var genIDVal int64
	if servingGen != nil {
		genIDVal = servingGen.GenerationID
		genIDPtr = &genIDVal
	}

	offset := 0
	if req.Cursor != "" {
		if raw, err := base64.RawURLEncoding.DecodeString(req.Cursor); err == nil {
			var cp cursorPayload
			if json.Unmarshal(raw, &cp) == nil && cp.Query == query && cp.Mode == mode && cp.GenID == genIDVal && cp.Offset >= 0 {
				offset = cp.Offset
			}
		}
	}

	// Empty query: return recently modified authorized files so dashboard has an instant live browse view
	if query == "" {
		rowIDs, err := s.Store.ListRecentPage(ctx, filter, limit+1, offset)
		if err != nil {
			return nil, err
		}
		next := ""
		if len(rowIDs) > limit {
			rowIDs = rowIDs[:limit]
			raw, _ := json.Marshal(cursorPayload{Offset: offset + limit, Mode: mode, GenID: genIDVal})
			next = base64.RawURLEncoding.EncodeToString(raw)
		}
		cards := make([]SearchCard, 0, len(rowIDs))
		for i, id := range rowIDs {
			f, err := s.Store.GetFileByRowID(ctx, id)
			if err != nil {
				continue
			}
			det, err := s.Store.GetFileDetail(ctx, f.FileID, genIDPtr)
			if err != nil || len(req.AllowedRoots) > 0 && !s.Store.FileVisible(ctx, &det.File, req.AllowedRoots) {
				continue
			}
			card := buildSearchCard(det, offset+i+1, []string{"recent"}, nil, "")
			cards = append(cards, card)
		}
		return &SearchResponse{
			Query:           "",
			NextCursor:      next,
			RequestedMode:   mode,
			EffectiveMode:   mode,
			TotalCandidates: len(cards),
			LatencyMs:       time.Since(start).Milliseconds(),
			Results:         cards,
		}, nil
	}

	// Lexical search (exact filename + FTS5 BM25)
	if effectiveMode == "hybrid" || effectiveMode == "keyword" {
		lexHits, _ = s.Store.SearchLexical(ctx, query, filter, 250)
	}

	// Merge & rank via Vector-First Reciprocal Rank Fusion
	type merged struct {
		fileRowID int64
		fileID    string
		rrfScore  float64
		semHit    *store.SemanticHit
		lexHit    *store.LexicalHit
		reasons   []string
	}
	byRow := map[int64]*merged{}

	// Limit semantic candidates to meaningful matches while keeping full coverage
	semCap := len(semHits)
	if semCap > 250 {
		semCap = 250
	}
	for i := 0; i < semCap; i++ {
		sh := semHits[i]
		// Vector-first weighting: semantic similarity gets primary RRF contribution
		score := 1.65 / float64(25+i+1)
		if sh.Score > 0.35 {
			score += sh.Score * 0.03
		}
		m := &merged{
			fileRowID: sh.FileRowID,
			fileID:    sh.FileID,
			rrfScore:  score,
			semHit:    &semHits[i],
			reasons:   append([]string(nil), sh.Reasons...),
		}
		byRow[sh.FileRowID] = m
	}

	for i := range lexHits {
		lh := lexHits[i]
		lexScore := 1.0 / float64(35+i+1)
		if lh.ExactFilename {
			lexScore += 0.045 // exact filename matches always earn strong placement
		}
		m, ok := byRow[lh.FileRowID]
		if !ok {
			m = &merged{
				fileRowID: lh.FileRowID,
				fileID:    lh.FileID,
			}
			byRow[lh.FileRowID] = m
		}
		m.rrfScore += lexScore
		m.lexHit = &lexHits[i]
		if lh.ExactFilename {
			m.reasons = appendUnique(m.reasons, "exact_filename")
		} else {
			m.reasons = appendUnique(m.reasons, "keyword")
		}
	}

	ranked := make([]*merged, 0, len(byRow))
	for _, m := range byRow {
		ranked = append(ranked, m)
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].rrfScore != ranked[j].rrfScore {
			return ranked[i].rrfScore > ranked[j].rrfScore
		}
		return ranked[i].fileID < ranked[j].fileID
	})

	total := len(ranked)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}

	cards := make([]SearchCard, 0, end-offset)
	for idx, m := range ranked[offset:end] {
		det, err := s.Store.GetFileDetail(ctx, m.fileID, genIDPtr)
		if err != nil || len(req.AllowedRoots) > 0 && !s.Store.FileVisible(ctx, &det.File, req.AllowedRoots) {
			continue
		}
		excerpt := ""
		if det.Sample != nil && det.Sample.SampleText != "" {
			if strings.Contains(strings.ToLower(det.Sample.SampleText), strings.ToLower(query)) {
				excerpt = makeSearchExcerpt(det.Sample.SampleText, query)
			}
		}
		card := buildSearchCard(det, offset+idx+1, m.reasons, m.semHit, excerpt)
		cards = append(cards, card)
	}

	nextCursor := ""
	if end < total {
		cpBytes, _ := json.Marshal(cursorPayload{Offset: end, Query: query, Mode: mode, GenID: genIDVal})
		nextCursor = base64.RawURLEncoding.EncodeToString(cpBytes)
	}

	return &SearchResponse{
		Query:             query,
		RequestedMode:     mode,
		EffectiveMode:     effectiveMode,
		DegradationReason: degradation,
		TotalCandidates:   total,
		LatencyMs:         time.Since(start).Milliseconds(),
		Results:           cards,
		NextCursor:        nextCursor,
	}, nil
}

func buildSearchCard(det *store.FileDetail, rank int, reasons []string, sem *store.SemanticHit, excerpt string) SearchCard {
	f := det.File
	card := SearchCard{
		FileID:              f.FileID,
		FileRevision:        f.FileRevision,
		RootID:              f.RootID,
		RootLabel:           f.RootLabel,
		AbsolutePath:        f.AbsolutePath,
		RelativePath:        f.RelativePath,
		Filename:            f.Filename,
		Extension:           f.Extension,
		MimeType:            f.MimeType,
		FileFamily:          f.FileFamily,
		SizeBytes:           f.SizeBytes,
		FirstSeenAt:         formatUTC(f.FirstSeenAt),
		ModifiedAt:          formatUTC(f.ModifiedAt),
		IndexState:          f.IndexState,
		EmbeddingGeneration: det.EmbeddingGen,
		Rank:                rank,
		MatchReasons:        reasons,
		MatchedExcerpt:      excerpt,
		CoverageLabel:       "Cataloged, contents not inspected",
	}
	if f.IndexedAt != nil {
		card.IndexedAt = formatUTC(*f.IndexedAt)
	}
	if title, ok := f.Facts["title"].(string); ok {
		card.Title = title
	}
	if det.Sample != nil {
		card.SampleMethod = det.Sample.Method
		card.SampleRange = det.Sample.Ranges
		card.SampleTruncated = det.Sample.SampleTruncated
		card.CoverageLabel = formatCoverageLabel(det.Sample)
	}
	if det.Summary != nil {
		card.ContentSummary = det.Summary.ContentSummary
		card.SummaryModel = det.Summary.SummaryModel
		card.Keywords = extractStrSlice(det.Summary.Generated, "keywords")
		card.Topics = extractStrSlice(det.Summary.Generated, "topics")
	}
	if sem != nil {
		sc := round4(sem.Score)
		card.SemanticScore = &sc
		if sem.HasFilename {
			fs := round4(sem.FilenameScore)
			card.FilenameScore = &fs
		}
		if sem.HasSummary {
			ss := round4(sem.SummaryScore)
			card.SummaryScore = &ss
		}
	}
	return card
}

func formatCoverageLabel(sa *store.SampleRecord) string {
	if sa != nil {
		switch sa.Method {
		case "zip_directory":
			return "ZIP directory · names only"
		case "7z_header":
			return "7z header only"
		case "svg_metadata":
			return "SVG metadata only"
		case "image_metadata":
			return "Image metadata"
		case "raw_metadata":
			return "RAW photo metadata"
		case "audio_metadata":
			return "Audio metadata"
		case "mp4_metadata", "matroska_metadata", "avi_metadata", "asf_metadata", "mpegts_metadata", "mpegps_metadata", "flv_metadata", "ogg_metadata":
			return "Media metadata"
		case "nfo_metadata":
			return "Media NFO metadata"
		case "xmp_metadata":
			return "XMP sidecar metadata"
		case "video_frames":
			var frames int
			for _, r := range sa.Ranges {
				if r.Kind == "frame" {
					frames++
				}
			}
			if frames == 1 {
				return "1 video frame"
			}
			return fmt.Sprintf("%d video frames", frames)
		case "swf_header", "sqlite_header":
			return "Header metadata only"
		case "iwork_metadata":
			return "Package metadata only"
		case "iwork_preview":
			return "Embedded document preview"
		}
	}
	if sa != nil && (sa.Method == "pdf_text_v2" || sa.Method == "pdf_vlm" || sa.Method == "pdf_vlm_mixed" || sa.Method == "pdf_ocr" || sa.Method == "pdf_mixed") {
		if len(sa.Ranges) == 0 {
			return "No readable text in the preview"
		}
		var ranges []string
		for _, r := range sa.Ranges {
			s := fmt.Sprint(r.Start)
			if r.End > r.Start {
				s += fmt.Sprintf("–%d", r.End)
			}
			ranges = append(ranges, s)
		}
		label := fmt.Sprintf("Pages %s of %d", strings.Join(ranges, ", "), sa.Ranges[0].Total)
		switch sa.Method {
		case "pdf_vlm", "pdf_vlm_mixed":
			label += " · VLM transcription"
		case "pdf_ocr", "pdf_mixed":
			label += " · Legacy OCR"
		}
		return label
	}
	if sa == nil || len(sa.Ranges) == 0 {
		return "Cataloged, contents not inspected"
	}
	r := sa.Ranges[0]
	if r.Kind == "image" {
		return "Downscaled visual preview"
	}
	if r.Total > 0 {
		return fmt.Sprintf("%s %d–%d of %d", capitalize(r.Kind), r.Start, r.End, r.Total)
	}
	if r.Sheet != "" {
		return fmt.Sprintf("Sheet %s rows %d–%d", r.Sheet, r.Start, r.End)
	}
	return fmt.Sprintf("%s %d–%d", capitalize(r.Kind), r.Start, r.End)
}

// --- Inspect, Read, Find in File ---

type InspectResponse struct {
	VisionProfileID    int64                `json:"vision_profile_rowid,omitempty"`
	CanSummarize       bool                 `json:"can_summarize"`
	NamesOnly          bool                 `json:"names_only"`
	File               store.FileRecord     `json:"file"`
	Sample             *store.SampleRecord  `json:"sample,omitempty"`
	Summary            *store.SummaryRecord `json:"summary,omitempty"`
	HasFilenameVector  bool                 `json:"has_filename_vector"`
	HasSummaryVector   bool                 `json:"has_summary_vector"`
	EmbeddingGen       *int64               `json:"embedding_generation,omitempty"`
	CoverageLabel      string               `json:"coverage_label"`
	SupportedSelectors []string             `json:"supported_selectors"`
	FirstSeenAtRFC     string               `json:"first_seen_at_rfc"`
	ModifiedAtRFC      string               `json:"modified_at_rfc"`
}

func (s *Service) InspectFile(ctx context.Context, fileID string, allowedRoots []string) (*InspectResponse, error) {
	servingGen, _ := s.Store.ActiveGeneration(ctx)
	var genIDPtr *int64
	if servingGen != nil {
		id := servingGen.GenerationID
		genIDPtr = &id
	}
	det, err := s.Store.GetFileDetail(ctx, fileID, genIDPtr)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeFileAccess(ctx, &det.File, allowedRoots); err != nil {
		return nil, err
	}
	pipe, visionID, err := s.previewPipeline(ctx, &det.File)
	if err != nil {
		return nil, err
	}
	return &InspectResponse{
		VisionProfileID:    visionID,
		NamesOnly:          pipe == "",
		CanSummarize:       strings.HasPrefix(pipe, "label_selected:") && (det.Sample == nil || det.Sample.Method != "svg_metadata"),
		File:               det.File,
		Sample:             det.Sample,
		Summary:            det.Summary,
		HasFilenameVector:  det.HasNameVec,
		HasSummaryVector:   det.HasSumVec,
		EmbeddingGen:       det.EmbeddingGen,
		CoverageLabel:      formatCoverageLabel(det.Sample),
		SupportedSelectors: extract.SupportedSelectors(det.File.FileFamily, det.File.Extension),
		FirstSeenAtRFC:     formatUTC(det.File.FirstSeenAt),
		ModifiedAtRFC:      formatUTC(det.File.ModifiedAt),
	}, nil
}

type ReadFileRequest struct {
	FileID       string           `json:"file_id"`
	FileRevision int64            `json:"file_revision"`
	Selector     extract.Selector `json:"selector"`
	AllowedRoots []string         `json:"-"`
}

func (s *Service) ReadFile(ctx context.Context, req ReadFileRequest) (*extract.ReadOutput, error) {
	f, err := s.Store.GetFileByID(ctx, req.FileID)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeFileAccess(ctx, f, req.AllowedRoots); err != nil {
		return nil, err
	}
	if req.FileRevision > 0 && f.FileRevision != req.FileRevision {
		return nil, fmt.Errorf("%w: file changed (current revision %d, requested %d); call inspect_file again", store.ErrRevisionConflict, f.FileRevision, req.FileRevision)
	}
	out, err := s.Engine.ReadSource(ctx, f, req.Selector)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeFileAccess(ctx, f, req.AllowedRoots); err != nil {
		return nil, err
	}
	return out, nil
}

type FindInFileRequest struct {
	FileRevision int64    `json:"file_revision,omitempty"`
	FileID       string   `json:"file_id"`
	Query        string   `json:"query"`
	MaxHits      int      `json:"max_hits,omitempty"`
	AllowedRoots []string `json:"-"`
}

type FindInFileResponse struct {
	FileID       string                `json:"file_id"`
	FileRevision int64                 `json:"file_revision"`
	Filename     string                `json:"filename"`
	Query        string                `json:"query"`
	Matches      []extract.SearchMatch `json:"matches"`
}

func (s *Service) FindInFile(ctx context.Context, req FindInFileRequest) (*FindInFileResponse, error) {
	f, err := s.Store.GetFileByID(ctx, req.FileID)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeFileAccess(ctx, f, req.AllowedRoots); err != nil {
		return nil, err
	}
	if req.FileRevision > 0 && req.FileRevision != f.FileRevision {
		return nil, fmt.Errorf("%w: reopen the file to search the latest revision", store.ErrRevisionConflict)
	}
	matches, err := s.Engine.FindSource(ctx, f, req.Query, req.MaxHits)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeFileAccess(ctx, f, req.AllowedRoots); err != nil {
		return nil, err
	}
	return &FindInFileResponse{
		FileID:       f.FileID,
		FileRevision: f.FileRevision,
		Filename:     f.Filename,
		Query:        req.Query,
		Matches:      matches,
	}, nil
}

// EnrichFileNow queues an immediate bounded extract + VLM summary job for a specific file.
func (s *Service) EnrichFileNow(ctx context.Context, fileID string) error {
	f, err := s.Store.GetFileByID(ctx, fileID)
	if err != nil {
		return err
	}
	if err := s.authorizeFileAccess(ctx, f, nil); err != nil {
		return err
	}
	if f.Facts["processing_reason"] == "encrypted" {
		return errors.New("this file is encrypted. Index an unlocked copy to enable previews")
	}
	pipe, _, err := s.previewPipeline(ctx, f)
	if err != nil {
		return err
	}
	if pipe == "" {
		return errors.New("this folder is set to filenames only")
	}
	if err := s.Store.EnqueueJob(ctx, f.FileRowID, f.FileRevision, "refresh_file", pipe); err != nil {
		return err
	}
	s.Engine.WakeWorkers()
	return nil
}

// Inspect and enqueue share the same permission decision. A missing grant
// permits a local preview only, never a request to a model.
func (s *Service) previewPipeline(ctx context.Context, f *store.FileRecord) (string, int64, error) {
	overrides, err := s.Store.ListCurationOverrides(ctx, f.RootID)
	if err != nil {
		return "", 0, err
	}
	for _, o := range overrides {
		if o.RelativeFolder == "" || policy.MatchSubtree(f.RelativePath, o.RelativeFolder) {
			return "", 0, nil
		}
	}
	primaryID, visionID, err := s.Store.PreviewRoute(ctx, f.RootID)
	if err != nil {
		return "", 0, err
	}
	if f.FileFamily == "audio" || f.MimeType == "image/jxl" ||
		(f.FileFamily == "video" && (visionID == 0 || s.Config.Sampling.FFmpegPath == "")) ||
		(f.FileFamily == "image" && policy.ReaderExtension(f.Extension) != "svg" && (visionID == 0 || extract.RequiresFFmpeg(f.MimeType) && s.Config.Sampling.FFmpegPath == "")) {
		return "extract_titles:manual", 0, nil
	}
	if primaryID != 0 {
		return fmt.Sprintf("label_selected:p%d:manual", primaryID), visionID, nil
	}
	return "extract_titles:manual", 0, nil
}

// RevealInFinder opens the containing folder with the file selected on macOS (local dashboard operator convenience).
func (s *Service) RevealInFinder(ctx context.Context, fileID string) error {
	if runtime.GOOS != "darwin" {
		return errors.New("reveal in finder is supported on macOS only")
	}
	f, err := s.Store.GetFileByID(ctx, fileID)
	if err != nil {
		return err
	}
	if err := s.authorizeFileAccess(ctx, f, nil); err != nil {
		return err
	}
	return exec.CommandContext(ctx, "open", "-R", f.AbsolutePath).Run()
}

// OpenPrivacySettings opens macOS Privacy & Security -> Files and Folders on the local host.
func (s *Service) OpenPrivacySettings(ctx context.Context) error {
	if runtime.GOOS != "darwin" {
		return errors.New("privacy settings shortcut is supported on macOS only")
	}
	return exec.CommandContext(ctx, "open", "x-apple.systempreferences:com.apple.preference.security?Privacy_FilesAndFolders").Run()
}

// ReconnectFolder verifies read access to an existing watched folder, refreshes
// its volume identity if a mount changed, and starts a scan without discarding
// indexed files, embeddings, summaries, exclusions or model permissions.
func (s *Service) ReconnectFolder(ctx context.Context, rootID, actor string) error {
	root, err := s.Store.GetRoot(ctx, rootID)
	if err != nil {
		return err
	}
	if !root.Enabled || root.RemovalPending {
		return store.ErrNotFound
	}
	info, err := policy.StatRoot(root.AbsolutePath)
	if err != nil {
		return err
	}
	f, err := os.Open(root.AbsolutePath)
	if err != nil {
		return err
	}
	_, readErr := f.Readdirnames(1)
	_ = f.Close()
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return readErr
	}
	mountID, err := policy.MountIdentity(root.AbsolutePath, info)
	if err != nil {
		return err
	}
	if err := s.Store.ReconnectRoot(ctx, rootID, mountID, actor); err != nil {
		return err
	}
	s.Engine.TriggerScan(rootID)
	s.Engine.ReloadWatches()
	return nil
}

func (s *Service) authorizeFileAccess(ctx context.Context, f *store.FileRecord, allowedRoots []string) error {
	if !s.Store.FileVisible(ctx, f, allowedRoots) {
		return store.ErrNotFound
	}
	return nil
}

// --- Status & Folder / Model Management ---

type IndexStatus struct {
	PDFReaderAvailable bool                       `json:"pdf_reader_available"`
	Status             string                     `json:"status"` // "ready" | "indexing" | "degraded" | "paused"
	ConfigRevision     int64                      `json:"config_revision,omitzero"`
	IndexingPaused     bool                       `json:"indexing_paused"`
	ActiveScans        int                        `json:"active_scans"`
	NextScanAt         *int64                     `json:"next_scan_at,omitempty"`
	ResumeAt           *int64                     `json:"resume_at,omitempty"`
	Platform           string                     `json:"platform,omitzero"`
	ScanDailyAt        string                     `json:"scan_daily_at,omitzero"`
	ScanTimezone       string                     `json:"scan_timezone,omitzero"`
	DBSizeBytes        int64                      `json:"db_size_bytes,omitzero"`
	ServingGeneration  *store.EmbeddingGeneration `json:"serving_generation,omitempty"`
	ActiveSummarizer   *store.ModelProfile        `json:"active_summarizer,omitempty"`
	ActiveEmbeddings   *store.ModelProfile        `json:"active_embeddings,omitempty"`
	ReadyEmbeddings    []int64                    `json:"ready_embeddings,omitzero"`
	ModelRoutes        []store.ModelProfile       `json:"model_routes,omitzero"`
	ModelHealth        []models.HealthSnapshot    `json:"model_health,omitzero"`
	Queue              store.QueueStats           `json:"queue"`
	Roots              []store.RootStats          `json:"roots"`
	TotalFiles         int                        `json:"total_files"`
	TotalFilenameVecs  int                        `json:"total_filename_vectors"`
	TotalSummaryVecs   int                        `json:"total_summary_vectors"`
	TotalSummaries     int                        `json:"total_summaries"`
	BinaryPath         string                     `json:"binary_path,omitzero"`
	SocketPath         string                     `json:"socket_path,omitzero"`
	ListenAddr         string                     `json:"listen_addr,omitzero"`
	HTTPMCPEnabled     bool                       `json:"http_mcp_enabled"`
	DegradedReasons    []string                   `json:"degraded_reasons,omitempty"`
}

// Directory registrations belong to the running daemon, while the check
// cadence and last successful observations survive restarts.
func (s *Service) monitoring(roots []store.RootStats, paused bool) {
	for i := range roots {
		r := &roots[i]
		switch {
		case paused:
			r.Watch.State = "paused"
		case r.Health == "offline":
			r.Watch.State = "offline"
		default:
			r.Watch = s.Engine.WatchStatus(r.RootID)
		}
	}
}

func (s *Service) GetIndexStatus(ctx context.Context, allowedRoots []string) (*IndexStatus, error) {
	settings, err := s.Store.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	servingGen, _ := s.Store.ActiveGeneration(ctx)
	var genIDPtr *int64
	if servingGen != nil {
		id := servingGen.GenerationID
		genIDPtr = &id
	}
	rootStats, err := s.Store.GetRootStats(ctx, allowedRoots, genIDPtr)
	if err != nil {
		return nil, err
	}
	s.monitoring(rootStats, settings.IndexingPaused)
	qs, err := s.Store.GetQueueStats(ctx, allowedRoots...)
	if err != nil {
		return nil, err
	}

	// Begin with the data a scoped search client may see. Daemon configuration,
	// model destinations and host-wide activity belong to local callers only.
	status := &IndexStatus{
		PDFReaderAvailable: extract.PDFReaderAvailable(),
		IndexingPaused:     settings.IndexingPaused,
		ResumeAt:           settings.ResumeAt,
		Queue:              qs,
		Roots:              rootStats,
		HTTPMCPEnabled:     s.Config.HTTPMCP.Enabled,
	}
	if len(allowedRoots) == 0 {
		if err := s.addLocalStatus(ctx, status, settings, servingGen); err != nil {
			return nil, err
		}
	}
	degraded := status.DegradedReasons
	for _, r := range rootStats {
		if r.NextScanAt != nil && (status.NextScanAt == nil || *r.NextScanAt < *status.NextScanAt) {
			status.NextScanAt = r.NextScanAt
		}
		if len(allowedRoots) > 0 && r.Watch.Checking {
			status.ActiveScans++
		}
		status.TotalFiles += r.TotalFiles
		status.TotalFilenameVecs += r.FilenameVectors
		status.TotalSummaryVecs += r.SummaryVectors
		status.TotalSummaries += r.SummariesCount
		switch r.Health {
		case "unknown":
			degraded = append(degraded, fmt.Sprintf("Waiting for access to %q — check folder permissions", r.Label))
		case "offline":
			switch r.OfflineReason {
			case "root_permission_denied":
				degraded = append(degraded, fmt.Sprintf("Permission needed for %q — allow folder access and reconnect", r.Label))
			case "mount_changed":
				degraded = append(degraded, fmt.Sprintf("Drive or mount changed for %q — reconnect the folder to resume indexing", r.Label))
			default:
				degraded = append(degraded, fmt.Sprintf("Folder %q is unavailable — check access and rescan", r.Label))
			}
		case "degraded":
			degraded = append(degraded, fmt.Sprintf("Incomplete scan of %q — existing files retained", r.Label))
		}
	}
	if qs.Dead > 0 && qs.Queued+qs.Leased == 0 {
		if qs.Dead == 1 {
			degraded = append(degraded, "One job failed. Review it in Activity.")
		} else {
			degraded = append(degraded, fmt.Sprintf("%d indexing jobs failed. Review them in Activity.", qs.Dead))
		}
	}

	status.DegradedReasons = degraded
	switch {
	case settings.IndexingPaused:
		status.Status = "paused"
	case len(degraded) > 0:
		status.Status = "degraded"
	case status.ActiveScans > 0 || qs.Queued > 0 || qs.Leased > 0:
		status.Status = "indexing"
	default:
		status.Status = "ready"
	}
	return status, nil
}

func (s *Service) addLocalStatus(ctx context.Context, status *IndexStatus, settings store.Settings, servingGen *store.EmbeddingGeneration) error {
	routes, err := s.Store.ModelChain(ctx, "")
	if err != nil {
		return err
	}
	var sumProf, embProf *store.ModelProfile
	counts := map[string]int{}
	for i := range routes {
		p := &routes[i]
		counts[p.Role]++
		if p.Role == "summarizer" && sumProf == nil {
			sumProf = p
		} else if p.Role == "embeddings" && embProf == nil {
			embProf = p
		}
	}

	// Both roles are optional. A deliberate keyword-only installation is healthy.
	var degraded []string
	for _, p := range []*store.ModelProfile{sumProf, embProf} {
		if p == nil {
			continue
		}
		if h, ok := s.Models.GetHealth(p.ProfileRowID); ok && (h.Status == "offline" || h.Status == "degraded") {
			message := fmt.Sprintf("Primary %s model %q is %s. ", p.Role, p.ProfileID, h.Status)
			if counts[p.Role] > 1 {
				message += "CyberData will try eligible fallbacks."
			} else {
				message += "Keyword search is still available."
			}
			degraded = append(degraded, message)
		}
	}

	ready, err := s.Store.ReadyEmbeddings(ctx)
	if err != nil {
		return err
	}
	status.ReadyEmbeddings = ready
	status.Platform = runtime.GOOS
	status.ActiveScans = s.Engine.ActiveScans()
	status.ConfigRevision = settings.ConfigRevision
	status.ScanDailyAt = settings.ScanDailyAt
	status.ScanTimezone = settings.ScanTimezone
	status.DBSizeBytes = s.Store.DBSizeBytes()
	status.ServingGeneration = servingGen
	status.ActiveSummarizer = sumProf
	status.ActiveEmbeddings = embProf
	status.ModelHealth = s.Models.AllHealth()
	status.ModelRoutes = routes
	status.BinaryPath = s.BinaryPath
	status.SocketPath = s.Config.SocketPath
	status.ListenAddr = s.Config.Listen
	status.DegradedReasons = degraded
	return nil
}

type FolderDetail struct {
	Stats          store.RootStats          `json:"stats"`
	Exclusions     []store.RootExclusion    `json:"exclusions"`
	Overrides      []store.CurationOverride `json:"overrides"`
	Grants         []store.RootModelGrant   `json:"grants"`
	CurationPlans  []store.CurationPlan     `json:"curation_plans"`
	LatestScan     *store.ScanRun           `json:"latest_scan,omitempty"`
	AllowContent   bool                     `json:"allow_content"`
	PartialContent bool                     `json:"partial_content"`
	NamesOnly      bool                     `json:"names_only"`
}

func (s *Service) ListFolderDetails(ctx context.Context) ([]FolderDetail, error) {
	servingGen, _ := s.Store.ActiveGeneration(ctx)
	var genIDPtr *int64
	if servingGen != nil {
		id := servingGen.GenerationID
		genIDPtr = &id
	}
	stats, err := s.Store.GetRootStats(ctx, nil, genIDPtr)
	if err != nil {
		return nil, err
	}
	settings, err := s.Store.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	s.monitoring(stats, settings.IndexingPaused)
	routes, err := s.Store.ModelChain(ctx, "")
	if err != nil {
		return nil, err
	}
	out := make([]FolderDetail, 0, len(stats))
	for _, st := range stats {
		exs, _ := s.Store.ListExclusions(ctx, st.RootID)
		ovs, _ := s.Store.ListCurationOverrides(ctx, st.RootID)
		grants, _ := s.Store.ListRootGrants(ctx, st.RootID)
		plans, _ := s.Store.ListCurationPlans(ctx, st.RootID)
		scan, _ := s.Store.LatestScanRun(ctx, st.RootID)

		permitted := 0
		for _, p := range routes {
			for _, g := range grants {
				if g.ProfileRowID == p.ProfileRowID && g.MaxPayload == "selected_content" {
					permitted++
				}
			}
		}
		namesOnly := false
		for _, ov := range ovs {
			if ov.RelativeFolder == "" {
				namesOnly = true
			}
		}
		if exs == nil {
			exs = []store.RootExclusion{}
		}
		if ovs == nil {
			ovs = []store.CurationOverride{}
		}
		if grants == nil {
			grants = []store.RootModelGrant{}
		}
		if plans == nil {
			plans = []store.CurationPlan{}
		}
		out = append(out, FolderDetail{
			Stats:          st,
			Exclusions:     exs,
			Overrides:      ovs,
			Grants:         grants,
			CurationPlans:  plans,
			LatestScan:     scan,
			AllowContent:   permitted > 0,
			PartialContent: permitted > 0 && permitted < len(routes),
			NamesOnly:      namesOnly,
		})
	}
	return out, nil
}

type AddFolderRequest struct {
	ConfigRevision int64  `json:"config_revision,omitempty"`
	Path           string `json:"path"`
	Label          string `json:"label"`
	AllowContent   bool   `json:"allow_content"`
	NamesOnly      bool   `json:"names_only"`
}

func (s *Service) AddFolder(ctx context.Context, req AddFolderRequest, actor string) (store.Root, error) {
	p := config.ExpandHome(strings.TrimSpace(req.Path))
	if !filepath.IsAbs(p) {
		return store.Root{}, errors.New("choose a folder or enter its full path")
	}
	r, err := s.Store.AddWatchedRoot(ctx, req.ConfigRevision, p, strings.TrimSpace(req.Label), req.NamesOnly, req.AllowContent, actor)
	if err != nil {
		return store.Root{}, err
	}
	s.Engine.TriggerScan(r.RootID)
	s.Engine.ReloadWatches()
	return r, nil
}

func (s *Service) RemoveFolder(ctx context.Context, rootID, actor string) error {
	if err := s.Store.MarkRootForRemoval(ctx, rootID, actor); err != nil {
		return err
	}
	s.Engine.StopScan(rootID)
	s.Engine.ReloadWatches()
	s.Engine.WakeCleanup()
	return nil
}

func (s *Service) SetFolderContentPermission(ctx context.Context, rootID string, profileID int64, allowContent bool, actor string) error {
	if err := s.Store.SetActiveGrants(ctx, rootID, profileID, allowContent, actor); err != nil {
		return err
	}
	s.Engine.StopScan(rootID)
	s.Engine.TriggerScan(rootID)
	return nil
}

func (s *Service) SetFolderNamesOnly(ctx context.Context, rootID, relFolder string, namesOnly bool, actor string) error {
	if err := s.Store.SetCurationOverride(ctx, rootID, relFolder, namesOnly, actor); err != nil {
		return err
	}
	if namesOnly {
		s.Engine.StopScan(rootID)
	}
	s.Engine.TriggerScan(rootID)
	return nil
}

func (s *Service) AddSubfolderExclusion(ctx context.Context, rootID, relPath, actor string) (store.RootExclusion, error) {
	ex, err := s.Store.AddExclusion(ctx, rootID, relPath, actor)
	if err != nil {
		return store.RootExclusion{}, err
	}
	s.Engine.StopScan(rootID)
	s.Engine.ReloadWatches()
	s.Engine.WakeCleanup()
	s.Engine.TriggerScan(rootID)
	return ex, nil
}

func (s *Service) RemoveSubfolderExclusion(ctx context.Context, exclusionID, actor string) error {
	rootID, err := s.Store.RemoveExclusion(ctx, exclusionID, actor)
	if err != nil {
		return err
	}
	s.Engine.ReloadWatches()
	s.Engine.TriggerScan(rootID)
	return nil
}

// --- Host Filesystem Browser (single level, never uploads, never recursive) ---

type BrowseEntry struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	IsDir       bool   `json:"is_dir"`
	IsLink      bool   `json:"is_link,omitempty"`
	Target      string `json:"target,omitempty"`
	AlreadyRoot bool   `json:"already_root"`
}

type BrowseResponse struct {
	Hostname  string        `json:"hostname"`
	Path      string        `json:"path"`
	Parent    string        `json:"parent,omitempty"`
	Entries   []BrowseEntry `json:"entries"`
	Shortcuts []BrowseEntry `json:"shortcuts,omitempty"`
}

func (s *Service) BrowseDirectory(ctx context.Context, dirPath string) (*BrowseResponse, error) {
	host, _ := os.Hostname()
	home, homeErr := os.UserHomeDir()
	if strings.TrimSpace(dirPath) == "" {
		if homeErr != nil {
			dirPath = "/"
		} else {
			dirPath = home
		}
	}
	dirPath = config.ExpandHome(dirPath)
	if err := policy.ValidateRootPath(dirPath); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(dirPath)
	if err != nil {
		return nil, err
	}
	// Resolve symlinked folders on Unix so cloud storage links (such as
	// OneDrive or Google Drive) open at the canonical directory that
	// CyberData will watch, without looping on circular links.
	if runtime.GOOS != "windows" {
		if linfo, lerr := os.Lstat(abs); lerr == nil && linfo.Mode()&os.ModeSymlink != 0 {
			if resolved, rerr := filepath.EvalSymlinks(abs); rerr == nil {
				abs = resolved
			}
		}
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("cannot read directory: %w", err)
	}
	if !info.IsDir() {
		return nil, errors.New("path is not a directory")
	}
	des, err := os.ReadDir(abs)
	if err != nil {
		return nil, fmt.Errorf("permission denied or unreadable: %w", err)
	}

	roots, _ := s.Store.ListRoots(ctx, true)
	isWatched := func(paths ...string) bool {
		for _, r := range roots {
			for _, candidate := range paths {
				if candidate != "" && policy.PathsOverlap(r.AbsolutePath, candidate) {
					return true
				}
			}
		}
		return false
	}

	var entries []BrowseEntry
	for _, de := range des {
		name := de.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		child := filepath.Join(abs, name)
		isLink := runtime.GOOS != "windows" && de.Type()&os.ModeSymlink != 0
		if isLink {
			targetInfo, statErr := os.Stat(child)
			if statErr != nil {
				if !errors.Is(statErr, fs.ErrPermission) {
					continue
				}
				entries = append(entries, BrowseEntry{
					Name:        name,
					Path:        child,
					IsDir:       true,
					IsLink:      true,
					AlreadyRoot: isWatched(child),
				})
				continue
			}
			if !targetInfo.IsDir() {
				continue
			}
			target := child
			if resolved, rerr := filepath.EvalSymlinks(child); rerr == nil {
				target = resolved
			}
			entries = append(entries, BrowseEntry{
				Name:        name,
				Path:        target,
				IsDir:       true,
				IsLink:      true,
				Target:      target,
				AlreadyRoot: isWatched(child, target),
			})
			continue
		}
		if !de.IsDir() || policy.SkipDirectory(de) {
			continue
		}
		resolved, _ := filepath.EvalSymlinks(child)
		entries = append(entries, BrowseEntry{
			Name:        name,
			Path:        child,
			IsDir:       true,
			AlreadyRoot: isWatched(child, resolved),
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	var shortcuts []BrowseEntry
	if runtime.GOOS == "darwin" && homeErr == nil && home != "" {
		shortcuts = cloudStorageShortcuts(home, isWatched)
	}

	parent := filepath.Dir(abs)
	if parent == abs {
		parent = ""
	}
	return &BrowseResponse{
		Hostname:  host,
		Path:      abs,
		Parent:    parent,
		Entries:   entries,
		Shortcuts: shortcuts,
	}, nil
}

// cloudStorageShortcuts surfaces Home and macOS File Provider cloud drives
// (such as OneDrive and Google Drive under ~/Library/CloudStorage) so users
// can select them directly without digging into the hidden Library folder.
func cloudStorageShortcuts(home string, isWatched func(...string) bool) []BrowseEntry {
	cloudDir := filepath.Join(home, "Library", "CloudStorage")
	des, err := os.ReadDir(cloudDir)
	if err != nil {
		return nil
	}
	var drives []BrowseEntry
	for _, de := range des {
		name := de.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		child := filepath.Join(cloudDir, name)
		info, statErr := os.Stat(child)
		if statErr != nil && !errors.Is(statErr, fs.ErrPermission) {
			continue
		}
		if statErr == nil && !info.IsDir() {
			continue
		}
		target := child
		if resolved, rerr := filepath.EvalSymlinks(child); rerr == nil {
			target = resolved
		}
		drives = append(drives, BrowseEntry{
			Name:        name,
			Path:        target,
			IsDir:       true,
			IsLink:      de.Type()&os.ModeSymlink != 0,
			Target:      target,
			AlreadyRoot: isWatched(child, target),
		})
	}
	if len(drives) == 0 {
		return nil
	}
	sort.Slice(drives, func(i, j int) bool {
		return strings.ToLower(drives[i].Name) < strings.ToLower(drives[j].Name)
	})
	out := make([]BrowseEntry, 0, len(drives)+1)
	out = append(out, BrowseEntry{Name: "Home", Path: home, IsDir: true})
	out = append(out, drives...)
	return out
}

// --- Operator Model Config ---

type ModelConfigView struct {
	ReadyEmbeddings     []int64                 `json:"ready_embeddings"`
	ConfigRevision      int64                   `json:"config_revision"`
	ActiveSummarizer    *int64                  `json:"active_summarizer_rowid,omitempty"`
	ActiveEmbeddings    *int64                  `json:"active_embeddings_rowid,omitempty"`
	SummarizerFallbacks []int64                 `json:"summarizer_fallbacks"`
	EmbeddingsFallbacks []int64                 `json:"embeddings_fallbacks"`
	Profiles            []store.ModelProfile    `json:"profiles"`
	Health              []models.HealthSnapshot `json:"health"`
}

func (s *Service) GetModelConfig(ctx context.Context) (*ModelConfigView, error) {
	st, err := s.Store.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	profs, err := s.Store.ListModelProfiles(ctx)
	if err != nil {
		return nil, err
	}
	routes, err := s.Store.ModelChain(ctx, "")
	if err != nil {
		return nil, err
	}
	ready, err := s.Store.ReadyEmbeddings(ctx)
	if err != nil {
		return nil, err
	}
	out := &ModelConfigView{
		ReadyEmbeddings:     ready,
		ConfigRevision:      st.ConfigRevision,
		SummarizerFallbacks: []int64{},
		EmbeddingsFallbacks: []int64{},
		Profiles:            profs,
		Health:              s.Models.AllHealth(),
	}
	for _, p := range routes {
		if p.Role == "summarizer" {
			if out.ActiveSummarizer == nil {
				out.ActiveSummarizer = &p.ProfileRowID
			} else {
				out.SummarizerFallbacks = append(out.SummarizerFallbacks, p.ProfileRowID)
			}
		} else if out.ActiveEmbeddings == nil {
			out.ActiveEmbeddings = &p.ProfileRowID
		} else {
			out.EmbeddingsFallbacks = append(out.EmbeddingsFallbacks, p.ProfileRowID)
		}
	}
	return out, nil
}

func (s *Service) AddModelProfile(ctx context.Context, expectedRev int64, p store.ModelProfile, placement, actor string) (store.ModelProfile, error) {
	saved, err := s.Store.AddModelProfile(ctx, expectedRev, p, placement, actor)
	if err == nil && placement != "saved" {
		s.modelsChanged(saved.Role)
	}
	return saved, err
}

func (s *Service) SetModelChain(ctx context.Context, expectedRev int64, role string, ids []int64, actor string) (int64, error) {
	rev, err := s.Store.SetModelChain(ctx, expectedRev, role, ids, actor)
	if err == nil {
		s.modelsChanged(role)
	}
	return rev, err
}

func (s *Service) DeleteModelProfile(ctx context.Context, expectedRev, profileRowID int64, actor string) (int64, error) {
	rev, changedRole, err := s.Store.DeleteModelProfile(ctx, expectedRev, profileRowID, actor)
	if err == nil {
		s.Models.ForgetHealth(profileRowID)
		if changedRole != "" {
			s.modelsChanged(changedRole)
		}
	}
	return rev, err
}

func (s *Service) modelsChanged(role string) {
	// Embedding workers backfill from the catalog. Only summarizer changes
	// require another curation pass over the watched folders.
	if role == "summarizer" {
		s.Engine.TriggerScan("")
	}
	s.Engine.WakeWorkers()
}

func (s *Service) TestModelProfile(ctx context.Context, profileRowID int64) (models.TestResult, error) {
	p, err := s.Store.GetModelProfile(ctx, profileRowID)
	if err != nil {
		return models.TestResult{}, err
	}
	result := s.Models.TestProfile(ctx, *p)
	if result.OK && p.Role == "embeddings" {
		if gen, err := s.Store.EmbeddingTarget(ctx, profileRowID); err == nil && gen != nil {
			if err := s.Models.CheckDimensions(*p, result.Dimensions, gen.Dimensions); err != nil {
				result.OK, result.Detail = false, err.Error()
			}
		}
	}
	return result, nil
}

func (s *Service) SetActiveModelProfile(ctx context.Context, expectedRev int64, role string, profileRowID int64, actor string) (int64, error) {
	newRev, err := s.Store.ActivateModelProfile(ctx, expectedRev, role, profileRowID, actor)
	if err != nil {
		return 0, err
	}
	s.modelsChanged(role)
	return newRev, nil
}

// --- Utilities ---

func formatUTC(ms int64) string {
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func appendUnique(sl []string, v string) []string {
	for _, x := range sl {
		if x == v {
			return sl
		}
	}
	return append(sl, v)
}

func round4(v float64) float64 {
	return float64(int(v*10000+0.5)) / 10000
}

func extractStrSlice(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	raw, ok := m[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, it := range raw {
		if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func makeSearchExcerpt(text, query string) string {
	lower := strings.ToLower(text)
	qLower := strings.ToLower(query)
	idx := strings.Index(lower, qLower)
	if idx < 0 {
		return ""
	}
	start := idx - 70
	if start < 0 {
		start = 0
	}
	end := idx + len(query) + 110
	if end > len(text) {
		end = len(text)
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
