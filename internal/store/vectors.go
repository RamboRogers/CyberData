// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
)

var (
	ErrInvalidVector = errors.New("invalid vector: empty, non-finite, or zero norm")
	ErrDimMismatch   = errors.New("vector dimension mismatch")
)

// NormalizeAndEncode validates finite values and nonzero L2 norm, L2-normalizes,
// and packs into little-endian float32 bytes for SQLite storage.
func NormalizeAndEncode(vec []float32) ([]byte, error) {
	if len(vec) == 0 {
		return nil, ErrInvalidVector
	}
	var sumSq float64
	for _, v := range vec {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return nil, ErrInvalidVector
		}
		sumSq += float64(v) * float64(v)
	}
	norm := math.Sqrt(sumSq)
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return nil, ErrInvalidVector
	}
	buf := make([]byte, len(vec)*4)
	inv := 1.0 / norm
	for i, v := range vec {
		nv := float32(float64(v) * inv)
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(nv))
	}
	return buf, nil
}

// NormalizeFloat32 returns a validated L2-normalized copy of vec.
func NormalizeFloat32(vec []float32) ([]float32, error) {
	if len(vec) == 0 {
		return nil, ErrInvalidVector
	}
	var sumSq float64
	for _, v := range vec {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return nil, ErrInvalidVector
		}
		sumSq += float64(v) * float64(v)
	}
	norm := math.Sqrt(sumSq)
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return nil, ErrInvalidVector
	}
	out := make([]float32, len(vec))
	inv := 1.0 / norm
	for i, v := range vec {
		out[i] = float32(float64(v) * inv)
	}
	return out, nil
}

// DotNormalizedBlob computes exact dot product (= cosine similarity for L2-normalized vectors)
// between a normalized query float32 slice and a stored little-endian float32 BLOB.
func DotNormalizedBlob(query []float32, blob []byte) (float64, error) {
	if len(blob) != len(query)*4 {
		return 0, fmt.Errorf("%w: query=%d blob=%d", ErrDimMismatch, len(query), len(blob)/4)
	}
	var sum float64
	for i, q := range query {
		bits := binary.LittleEndian.Uint32(blob[i*4:])
		v := math.Float32frombits(bits)
		sum += float64(q) * float64(v)
	}
	return sum, nil
}

// FilenameEmbeddingInput constructs the deterministic bounded filename + parent folder recipe.
// Never opens the file or includes absolute host paths.
func FilenameEmbeddingInput(relativePath, filename string) string {
	parent := ""
	if idx := strings.LastIndex(relativePath, "/"); idx > 0 {
		parent = relativePath[:idx]
		// Bound relative parent context to 4 trailing segments
		segs := strings.Split(parent, "/")
		if len(segs) > 4 {
			segs = segs[len(segs)-4:]
		}
		parent = strings.Join(segs, " / ")
	}
	if parent != "" {
		return fmt.Sprintf("File: %s\nFolder: %s", filename, parent)
	}
	return fmt.Sprintf("File: %s", filename)
}

// SummaryEmbeddingInput constructs the deterministic bounded summary recipe from content_summary only.
func SummaryEmbeddingInput(contentSummary string) string {
	s := strings.TrimSpace(contentSummary)
	if len(s) > 4000 {
		s = s[:4000]
	}
	return s
}

func HashString(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:16])
}

// VectorCandidate represents a single authorized file's vector blobs for scoring.
type VectorCandidate struct {
	FileRowID    int64
	FileID       string
	FilenameBlob []byte
	SummaryBlob  []byte
}

// SemanticHit holds the winning field score per file_id.
type SemanticHit struct {
	FileRowID     int64
	FileID        string
	Score         float64
	FilenameScore float64
	SummaryScore  float64
	HasFilename   bool
	HasSummary    bool
	Reasons       []string
}

// VectorSearcher is the replaceable vector backend interface (exact cosine in v1).
type VectorSearcher interface {
	Score(query []float32, candidates []VectorCandidate) ([]SemanticHit, error)
}

// ExactCosineSearcher implements exact cosine similarity over L2-normalized float32 blobs.
type ExactCosineSearcher struct{}

func (ExactCosineSearcher) Score(query []float32, candidates []VectorCandidate) ([]SemanticHit, error) {
	qNorm, err := NormalizeFloat32(query)
	if err != nil {
		return nil, err
	}
	const tieEpsilon = 1e-6
	hits := make([]SemanticHit, 0, len(candidates))
	for _, c := range candidates {
		var hit SemanticHit
		hit.FileRowID = c.FileRowID
		hit.FileID = c.FileID
		best := math.Inf(-1)

		if len(c.FilenameBlob) > 0 {
			sc, err := DotNormalizedBlob(qNorm, c.FilenameBlob)
			if err == nil && !math.IsNaN(sc) {
				hit.HasFilename = true
				hit.FilenameScore = sc
				best = sc
			}
		}
		if len(c.SummaryBlob) > 0 {
			sc, err := DotNormalizedBlob(qNorm, c.SummaryBlob)
			if err == nil && !math.IsNaN(sc) {
				hit.HasSummary = true
				hit.SummaryScore = sc
				if sc > best {
					best = sc
				}
			}
		}
		if !hit.HasFilename && !hit.HasSummary {
			continue
		}
		hit.Score = best
		if hit.HasFilename && hit.HasSummary {
			diff := hit.SummaryScore - hit.FilenameScore
			switch {
			case math.Abs(diff) <= tieEpsilon:
				hit.Reasons = []string{"semantic_summary", "semantic_filename"}
			case diff > 0:
				hit.Reasons = []string{"semantic_summary"}
			default:
				hit.Reasons = []string{"semantic_filename"}
			}
		} else if hit.HasSummary {
			hit.Reasons = []string{"semantic_summary"}
		} else {
			hit.Reasons = []string{"semantic_filename"}
		}
		hits = append(hits, hit)
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].FileID < hits[j].FileID
	})
	return hits, nil
}
