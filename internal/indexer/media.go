// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/RamboRogers/cyberdata/v2/internal/extract"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

// Dates, hashes, camera counters and encoding details help filter results,
// but none of them tells a user what is in the shot.
var mediaCounter = regexp.MustCompile(`^(?:[a-f0-9]{8,}|[0-9]+(?:p|k|fps|x[0-9]+)?|[a-z]{1,3}[0-9]+|[xh]26[45])$`)
var mediaUUID = regexp.MustCompile(`(?i)^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)

func genericMediaWord(word string) bool {
	if mediaCounter.MatchString(word) {
		return true
	}
	switch strings.TrimRight(word, "0123456789") {
	case "img", "dsc", "dscf", "dscn", "dji", "pxl", "mov", "mvi", "vid", "gopr", "gopro", "gh", "gx", "gp",
		"cam", "clip", "cimg", "pano", "sam", "screenshot", "screencast", "recording", "screen", "capture",
		"scan", "camera", "video", "movie", "photo", "pic", "image", "file", "untitled", "unknown", "default",
		"export", "output", "copy", "frame", "track", "chapter", "part", "take", "sample", "trim", "edited",
		"final", "new", "no", "name", "title", "of", "at", "am", "pm", "mp", "mkv", "webm", "hevc", "avc",
		"aac", "hdr", "av", "bluray", "web", "dl", "hd", "uhd":
		return true
	}
	return false
}

func descriptiveMediaName(s string) bool {
	if mediaUUID.MatchString(s) {
		return false
	}
	for _, word := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if genericMediaWord(word) {
			continue
		}
		letters := 0
		for _, r := range word {
			if unicode.IsLetter(r) {
				letters++
			}
		}
		if letters >= 2 {
			return true
		}
	}
	return false
}

func mediaHeader(method string) bool {
	switch method {
	case "image_metadata", "raw_metadata", "mp4_metadata", "matroska_metadata",
		"audio_metadata", "avi_metadata", "asf_metadata", "mpegts_metadata",
		"mpegps_metadata", "flv_metadata", "ogg_metadata":
		return true
	}
	return false
}

func hasDescriptiveMediaMetadata(facts map[string]any) bool {
	for _, key := range []string{"title", "description", "artist", "album", "album_artist", "composer"} {
		if s, ok := facts[key].(string); ok && descriptiveMediaName(s) {
			return true
		}
	}
	if subs := factStringSlice(facts["subjects"]); len(subs) > 0 {
		return true
	}
	return false
}

func factStringSlice(v any) []string {
	switch arr := v.(type) {
	case []string:
		return arr
	case []any:
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func factUint64(v any) uint64 {
	switch n := v.(type) {
	case uint64:
		return n
	case uint32:
		return uint64(n)
	case int:
		if n > 0 {
			return uint64(n)
		}
	case int64:
		if n > 0 {
			return uint64(n)
		}
	case float64:
		if n > 0 {
			return uint64(n)
		}
	}
	return 0
}

func formatMediaDuration(ms uint64) string {
	secs := ms / 1000
	if secs >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", secs/3600, (secs%3600)/60, secs%60)
	}
	return fmt.Sprintf("%02d:%02d", secs/60, secs%60)
}

func formatSampleRate(hz uint64) string {
	if hz%1000 == 0 {
		return fmt.Sprintf("%d kHz", hz/1000)
	}
	return fmt.Sprintf("%.1f kHz", float64(hz)/1000)
}

func formatChannels(ch uint64) string {
	switch ch {
	case 1:
		return "mono"
	case 2:
		return "stereo"
	case 6:
		return "5.1"
	case 8:
		return "7.1"
	default:
		return fmt.Sprintf("%dch", ch)
	}
}

// buildMediaMetadataSummary synthesizes a factual, searchable summary directly
// from locally extracted media headers without invoking a VLM or LLM.
func buildMediaMetadataSummary(f *store.FileRecord, res *extract.Result) *store.SummaryRecord {
	if res == nil || len(res.Facts) == 0 {
		return nil
	}
	facts := res.Facts
	str := func(k string) string {
		s, _ := facts[k].(string)
		return strings.TrimSpace(s)
	}
	format := str("format")
	family, _, _ := strings.Cut(res.MimeType, "/")
	if family == "" {
		family = f.FileFamily
	}
	kindWord := "media"
	switch family {
	case "audio":
		kindWord = "audio"
	case "video":
		kindWord = "video"
	case "image":
		kindWord = "photo"
	}
	prefix := strings.TrimSpace(format + " " + kindWord)
	if prefix == "" {
		prefix = "Media file"
	}

	var lead strings.Builder
	lead.WriteString(prefix)

	title := str("title")
	artist := str("artist")
	albumArtist := str("album_artist")
	album := str("album")
	composer := str("composer")
	genre := str("genre")
	date := str("date")
	capturedAt := str("captured_at")
	makeStr := str("camera_make")
	modelStr := str("camera_model")
	lens := str("lens_model")
	desc := str("description")
	subjects := factStringSlice(facts["subjects"])

	if title != "" {
		lead.WriteString(fmt.Sprintf(": %q", title))
	}
	displayArtist := artist
	if displayArtist == "" {
		displayArtist = albumArtist
	}
	if displayArtist != "" {
		lead.WriteString(" by " + displayArtist)
	}
	if album != "" {
		lead.WriteString(fmt.Sprintf(" from album %q", album))
	}
	if composer != "" && !strings.EqualFold(composer, displayArtist) {
		lead.WriteString(" (composer: " + composer + ")")
	}
	var parens []string
	if date != "" {
		parens = append(parens, date)
	}
	if genre != "" {
		parens = append(parens, genre)
	}
	if len(parens) > 0 {
		lead.WriteString(" (" + strings.Join(parens, ", ") + ")")
	}
	if family == "image" {
		cam := strings.TrimSpace(makeStr + " " + modelStr)
		if makeStr != "" && modelStr != "" && strings.HasPrefix(strings.ToLower(modelStr), strings.ToLower(makeStr)) {
			cam = modelStr
		}
		if cam != "" {
			lead.WriteString(" taken with " + cam)
			if lens != "" {
				lead.WriteString(" (" + lens + ")")
			}
		} else if lens != "" {
			lead.WriteString(" with lens " + lens)
		}
		if capturedAt != "" {
			lead.WriteString(" on " + strings.Replace(capturedAt, "T", " ", 1))
		}
	}

	var tech []string
	if trk := str("track_number"); trk != "" {
		tech = append(tech, "track "+trk)
	}
	if disc := str("disc_number"); disc != "" {
		tech = append(tech, "disc "+disc)
	}
	if w, h := factUint64(facts["width"]), factUint64(facts["height"]); w > 0 && h > 0 {
		tech = append(tech, fmt.Sprintf("%dx%d", w, h))
	}
	if dur := factUint64(facts["duration_ms"]); dur > 0 {
		tech = append(tech, formatMediaDuration(dur))
	}
	var audioParts []string
	if bps := factUint64(facts["bit_depth"]); bps > 0 {
		audioParts = append(audioParts, fmt.Sprintf("%d-bit", bps))
	}
	if sr := factUint64(facts["sample_rate_hz"]); sr > 0 {
		audioParts = append(audioParts, formatSampleRate(sr))
	}
	if ch := factUint64(facts["audio_channels"]); ch > 0 {
		audioParts = append(audioParts, formatChannels(ch))
	}
	if kbps := factUint64(facts["bitrate_kbps"]); kbps > 0 {
		audioParts = append(audioParts, fmt.Sprintf("%d kbps", kbps))
	}
	if len(audioParts) > 0 {
		tech = append(tech, strings.Join(audioParts, " "))
	}
	if codecs := factStringSlice(facts["codecs"]); len(codecs) > 0 {
		tech = append(tech, strings.Join(codecs, " / "))
	}
	if langs := factStringSlice(facts["languages"]); len(langs) > 0 {
		tech = append(tech, "languages: "+strings.Join(langs, ", "))
	}

	summary := lead.String() + "."
	if len(tech) > 0 {
		summary += " " + strings.Join(tech, ", ") + "."
	}
	if desc != "" && !strings.Contains(summary, desc) {
		if len(desc) > 220 {
			desc = desc[:220] + "…"
		}
		summary += " " + desc
	}
	if len(subjects) > 0 {
		summary += " Keywords: " + strings.Join(subjects, ", ") + "."
	}
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return nil
	}

	var keywords, topics, entities []string
	addUniq := func(dst *[]string, s string) {
		s = strings.TrimSpace(s)
		if s != "" && len(*dst) < 16 && !slices.Contains(*dst, s) {
			*dst = append(*dst, s)
		}
	}
	addUniq(&keywords, format)
	for _, c := range factStringSlice(facts["codecs"]) {
		addUniq(&keywords, c)
	}
	for _, l := range factStringSlice(facts["languages"]) {
		addUniq(&keywords, l)
	}
	if genre != "" {
		addUniq(&topics, genre)
	}
	for _, s := range subjects {
		addUniq(&topics, s)
	}
	for _, ent := range []string{artist, albumArtist, album, composer, makeStr, modelStr, lens} {
		addUniq(&entities, ent)
	}

	return &store.SummaryRecord{
		FileRowID:            f.FileRowID,
		FileRevision:         f.FileRevision,
		ProfileRowID:         0, // NULL in DB: locally synthesized from embedded metadata
		SummaryPromptVersion: "media-metadata-v1",
		SummaryInputHash:     res.SampleHash,
		ContentSummary:       summary,
		Generated: map[string]any{
			"keywords": keywords,
			"topics":   topics,
			"entities": entities,
		},
	}
}

// Serialize external decodes independently of model dispatch and native previews.
var decoderSlot = make(chan struct{}, 1)

// Reopen through the isolated sampler only when we need pixels. The two
// passes share a source budget and both verify the original stat signature.
// A codec error or timeout leaves searchable metadata available.
func (e *Engine) mediaPreview(ctx context.Context, f *store.FileRecord, job store.IndexJob, req sampleRequest, header *extract.Result) (*extract.Result, bool) {
	if strings.HasPrefix(header.MimeType, "audio/") || header.MimeType == "image/jxl" {
		return header, false
	}
	name := strings.TrimSuffix(f.Filename, filepath.Ext(f.Filename))
	if !strings.HasSuffix(job.PipelineKey, ":manual") && (hasDescriptiveMediaMetadata(header.Facts) || descriptiveMediaName(name)) {
		header.Facts["visual_status"] = "identified"
		return header, false
	}
	external := extract.RequiresFFmpeg(header.MimeType)
	if external && e.Config.Sampling.FFmpegPath == "" {
		header.Facts["visual_status"] = "no_decoder"
		return header, false
	}
	route, err := e.summarizers(ctx, f.RootID, true, true)
	header.Facts["visual_status"] = "no_vision"
	if err != nil || len(route.profiles) == 0 || !route.accepts(job.PipelineKey) {
		return header, false
	}
	if external {
		select {
		case decoderSlot <- struct{}{}:
			defer func() { <-decoderSlot }()
		case <-ctx.Done():
			return header, false
		}
	}
	if !e.previewAllowed(ctx, f, route.primary, route.profiles[0].ProfileRowID) {
		return header, false
	}
	// Only a detected JPEG selected for vision gets the photo allowance.
	// The name alone cannot raise the limit for a different format.
	jpeg := header.Method == "image_metadata" && header.MimeType == "image/jpeg"
	if jpeg {
		req.Budget.MaxSourceBytes = e.Config.Sampling.JPEGSourceLimit()
	}
	req.Budget.MaxSourceBytes -= header.SourceBytesRead
	header.Facts["visual_status"] = "unavailable"
	if req.Budget.MaxSourceBytes <= 0 {
		if jpeg {
			header.Facts["visual_status"] = "jpeg_limit"
		}
		return header, false
	}
	req.Budget.ImageMetadataOnly = false
	if external {
		req.Budget.FFmpegPath = e.Config.Sampling.FFmpegPath
	}
	result := sampleIsolated(ctx, req)
	if result.Code == "file_changed" || result.Code == "empty_file" {
		return nil, true
	}
	if result.Sample == nil {
		if jpeg && result.Code == "extract_budget" {
			header.Facts["visual_status"] = "jpeg_limit"
		}
		return header, false
	}
	if len(result.Sample.ImageJPEG) == 0 {
		header.SourceBytesRead += result.Sample.SourceBytesRead
		return header, false
	}
	result.Sample.SourceBytesRead += header.SourceBytesRead
	result.Sample.Facts["visual_status"] = "sampled"
	return result.Sample, false
}
