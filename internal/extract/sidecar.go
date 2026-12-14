// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"encoding/xml"
	"io"
	"slices"
	"strings"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

// sampleNFO parses Kodi/Jellyfin/Radarr/Sonarr XML .nfo sidecar files into structured facts
// and readable prose. Non-XML .nfo files fall back to bounded plain-text extraction.
func sampleNFO(mr *MeteredReaderAt, sniff []byte, b Budget) (*Result, error) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(sniff, []byte{0xef, 0xbb, 0xbf}))
	if !bytes.HasPrefix(trimmed, []byte("<")) {
		return samplePlainText(mr, "nfo", b)
	}
	buf, cut, err := otherPrefix(mr, sniff, 128<<10)
	if err != nil {
		return nil, err
	}
	dec := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(buf, []byte{0xef, 0xbb, 0xbf})))
	dec.Strict = false

	facts := mediaFacts{"format": "NFO"}
	var rootName string
	var stack []string
	var genres, directors, actors []string
	var plot, tagline, season, episode, studio string

	addUnique := func(dst *[]string, s string, capN int) {
		s = mediaString([]byte(s))
		if s != "" && len(*dst) < capN && !slices.Contains(*dst, s) {
			*dst = append(*dst, s)
		}
	}

	for tokens := 0; tokens < 4096; tokens++ {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if rootName == "" {
				rootName = name
			}
			stack = append(stack, name)
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if len(stack) == 0 {
				continue
			}
			val := mediaString(t)
			if val == "" {
				continue
			}
			cur := stack[len(stack)-1]
			parent := ""
			if len(stack) >= 2 {
				parent = stack[len(stack)-2]
			}
			switch cur {
			case "title":
				if parent == rootName {
					facts.setTag("title", val)
				}
			case "artist":
				facts.setTag("artist", val)
			case "album":
				facts.setTag("album", val)
			case "year", "premiered", "aired", "releasedate":
				facts.setTag("date", val)
			case "genre":
				addUnique(&genres, val, 8)
			case "director":
				addUnique(&directors, val, 4)
			case "studio":
				if studio == "" {
					studio = val
				}
			case "season":
				if season == "" {
					season = val
				}
			case "episode":
				if episode == "" {
					episode = val
				}
			case "tagline":
				if tagline == "" {
					tagline = val
				}
			case "plot", "outline", "biography", "review":
				if plot == "" && len(val) > 0 {
					plot = val
				}
			case "name":
				if parent == "actor" {
					addUnique(&actors, val, 8)
				}
			}
		}
	}

	switch rootName {
	case "movie", "tvshow", "episodedetails", "musicvideo", "album", "artist":
	default:
		return samplePlainText(mr, "nfo", b)
	}

	if len(genres) > 0 {
		facts["genre"] = strings.Join(genres, ", ")
	}
	if len(directors) > 0 {
		facts["artist"] = strings.Join(directors, ", ")
	}
	if len(actors) > 0 {
		facts["subjects"] = actors
	}
	var lines []string
	if title, _ := facts["title"].(string); title != "" {
		hdr := title
		if season != "" && episode != "" {
			hdr += " (S" + season + "E" + episode + ")"
		}
		if date, _ := facts["date"].(string); date != "" {
			hdr += " [" + date + "]"
		}
		lines = append(lines, hdr)
	}
	if len(genres) > 0 {
		lines = append(lines, "Genres: "+strings.Join(genres, ", "))
	}
	if len(directors) > 0 {
		lines = append(lines, "Director: "+strings.Join(directors, ", "))
	}
	if studio != "" {
		lines = append(lines, "Studio: "+studio)
	}
	if len(actors) > 0 {
		lines = append(lines, "Cast: "+strings.Join(actors, ", "))
	}
	if tagline != "" {
		lines = append(lines, tagline)
	}
	if plot != "" {
		facts.setTag("description", plot)
		lines = append(lines, plot)
	}
	text := strings.Join(lines, "\n")
	if text == "" {
		return samplePlainText(mr, "nfo", b)
	}
	return &Result{
		Method:    "nfo_metadata",
		MimeType:  "application/xml",
		Text:      text,
		Truncated: cut,
		Facts:     facts,
		Ranges:    []store.SampleRange{{Kind: "lines", Start: 1, End: len(lines)}},
	}, nil
}

// sampleXMP parses Lightroom/Darktable/DigiKam XMP sidecar files into allowlisted facts
// (title, description, creator, subjects/keywords, camera, lens, date) without GPS or private fields.
func sampleXMP(mr *MeteredReaderAt, sniff []byte, b Budget) (*Result, error) {
	buf, cut, err := otherPrefix(mr, sniff, 128<<10)
	if err != nil {
		return nil, err
	}
	dec := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(buf, []byte{0xef, 0xbb, 0xbf})))
	dec.Strict = false

	facts := mediaFacts{"format": "XMP"}
	var subjects []string
	var stack []string

	addSubject := func(s string) {
		s = mediaString([]byte(s))
		if s != "" && len(subjects) < 24 && !slices.Contains(subjects, s) {
			subjects = append(subjects, s)
		}
	}

	applyAttr := func(local, val string) {
		val = mediaString([]byte(val))
		if val == "" {
			return
		}
		switch strings.ToLower(local) {
		case "make":
			facts.setTag("camera_make", val)
		case "model":
			facts.setTag("camera_model", val)
		case "lens", "lensmodel":
			facts.setTag("lens_model", val)
		case "datetimeoriginal", "createdate":
			facts.setTag("captured_at", val)
		case "title":
			facts.setTag("title", val)
		case "description":
			facts.setTag("description", val)
		case "creator":
			facts.setTag("artist", val)
		}
	}

	for tokens := 0; tokens < 4096; tokens++ {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			local := strings.ToLower(t.Name.Local)
			stack = append(stack, local)
			for _, attr := range t.Attr {
				applyAttr(attr.Name.Local, attr.Value)
			}
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			val := mediaString(t)
			if val == "" || len(stack) == 0 {
				continue
			}
			cur := stack[len(stack)-1]
			if cur == "li" {
				// Walk up past rdf:Bag/Seq/Alt to find the property element
				for i := len(stack) - 2; i >= 0; i-- {
					p := stack[i]
					if p == "bag" || p == "seq" || p == "alt" {
						continue
					}
					switch p {
					case "title":
						facts.setTag("title", val)
					case "description":
						facts.setTag("description", val)
					case "creator":
						facts.setTag("artist", val)
					case "subject":
						addSubject(val)
					}
					break
				}
			} else {
				applyAttr(cur, val)
			}
		}
	}
	if len(subjects) > 0 {
		facts["subjects"] = subjects
	}
	var lines []string
	if v, _ := facts["title"].(string); v != "" {
		lines = append(lines, "Title: "+v)
	}
	if v, _ := facts["description"].(string); v != "" {
		lines = append(lines, "Description: "+v)
	}
	if v, _ := facts["artist"].(string); v != "" {
		lines = append(lines, "Creator: "+v)
	}
	if len(subjects) > 0 {
		lines = append(lines, "Keywords: "+strings.Join(subjects, ", "))
	}
	if mk, _ := facts["camera_make"].(string); mk != "" {
		cam := mk
		if md, _ := facts["camera_model"].(string); md != "" {
			cam += " " + md
		}
		lines = append(lines, "Camera: "+cam)
	}
	if lens, _ := facts["lens_model"].(string); lens != "" {
		lines = append(lines, "Lens: "+lens)
	}
	if dt, _ := facts["captured_at"].(string); dt != "" {
		lines = append(lines, "Captured: "+dt)
	}
	text := strings.Join(lines, "\n")
	if text == "" {
		return samplePlainText(mr, "xmp", b)
	}
	return &Result{
		Method:    "xmp_metadata",
		MimeType:  "application/rdf+xml",
		Text:      text,
		Truncated: cut,
		Facts:     facts,
		Ranges:    []store.SampleRange{{Kind: "lines", Start: 1, End: len(lines)}},
	}, nil
}
