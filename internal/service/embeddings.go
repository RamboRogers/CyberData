// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

// A fallback is a whole search against its own authorized documents. Even
// equal dimensions do not make two embedding models interchangeable.
func (s *Service) semanticSearch(ctx context.Context, query string, filter store.SearchFilter) ([]store.SemanticHit, *store.EmbeddingGeneration, string, error) {
	chain, err := s.Store.ModelChain(ctx, "embeddings")
	if err != nil {
		return nil, nil, "", err
	}
	if len(chain) == 0 {
		return nil, nil, "", errors.New("Add an embedding model in Models & System to search by meaning.")
	}

	// Limit total time spent waiting for providers and leave time for
	// subsequent attempts when a server accepts the connection but hangs.
	deadline := time.Now().Add(15 * time.Second)
	var unavailable bool
	for i, p := range chain {
		if ctx.Err() != nil {
			return nil, nil, "", ctx.Err()
		}
		gen, err := s.Store.EmbeddingTarget(ctx, p.ProfileRowID)
		if err != nil || gen == nil || gen.State == "building" {
			continue
		}
		eligible, err := s.Store.HasVectorCandidates(ctx, gen.GenerationID, p.ProfileRowID, filter)
		if err != nil {
			return nil, nil, "", err
		}
		if !eligible {
			continue
		}
		attempt, cancel := context.WithTimeout(ctx, time.Until(deadline)/time.Duration(len(chain)-i))
		vecs, err := s.Models.Embed(attempt, p, []string{query}, "query")
		cancel()
		if err != nil || s.Models.CheckDimensions(p, len(vecs[0]), gen.Dimensions) != nil {
			unavailable = true
			continue
		}
		candidates, err := s.Store.LoadVectorCandidates(ctx, gen.GenerationID, p.ProfileRowID, filter)
		if err != nil {
			return nil, nil, "", err
		}
		if len(candidates) == 0 {
			continue
		}
		hits, err := s.Searcher.Score(vecs[0], candidates)
		if err != nil {
			return nil, nil, "", err
		}
		note := ""
		if i > 0 {
			note = fmt.Sprintf("Searched by meaning with fallback %q.", p.ProfileID)
		}
		return hits, gen, note, nil
	}
	if unavailable {
		return nil, nil, "", errors.New("No embedding model could answer the query. Test the connections in Models & System.")
	}
	return nil, nil, "", errors.New("No indexed vectors for this selection yet. Check folder access or wait for indexing.")
}
