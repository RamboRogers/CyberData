// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"context"
	"fmt"
	"slices"

	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

// Snapshot only the destinations permitted to receive this payload. A
// profile may be allowed to curate names but barred from receiving previews.
type summaryRoute struct {
	primary  int64
	profiles []store.ModelProfile
	canLabel bool
}

func (r summaryRoute) accepts(pipeline string) bool {
	key := fmt.Sprintf(":p%d", r.primary)
	switch pipeline {
	case "media-v1" + key + ":vision", "portable-v1" + key, "portable-v1" + key + ":label", "portable-v1" + key + ":vision", "label_selected" + key, "label_selected" + key + ":manual":
		return true
	}
	return false
}

func (r summaryRoute) includes(id int64) bool {
	return slices.ContainsFunc(r.profiles, func(p store.ModelProfile) bool { return p.ProfileRowID == id })
}

func (e *Engine) summarizers(ctx context.Context, rootID string, content, vision bool) (summaryRoute, error) {
	var route summaryRoute
	chain, err := e.Store.ModelChain(ctx, "summarizer")
	if err != nil || len(chain) == 0 {
		return route, err
	}
	route.primary = chain[0].ProfileRowID
	for _, p := range chain {
		if vision && !models.SupportsVision(p) {
			continue
		}
		grant, ok, err := e.Store.GetRootGrant(ctx, rootID, p.ProfileRowID)
		if err != nil {
			return summaryRoute{}, err
		}
		if !ok || (content && grant != "selected_content") {
			continue
		}
		route.canLabel = route.canLabel || grant == "selected_content"
		route.profiles = append(route.profiles, p)
	}
	return route, nil
}

// Policy can change while an earlier destination is busy. Recheck the
// queued primary, actual recipient, file and content grant before sending.
func (e *Engine) previewAllowed(ctx context.Context, f *store.FileRecord, primary, recipient int64) bool {
	chain, err := e.Store.ModelChain(ctx, "summarizer")
	return err == nil && len(chain) > 0 && chain[0].ProfileRowID == primary &&
		slices.ContainsFunc(chain, func(p store.ModelProfile) bool { return p.ProfileRowID == recipient }) &&
		e.isFilePermittedForModel(ctx, f, recipient, true)
}
