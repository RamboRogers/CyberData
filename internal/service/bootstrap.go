// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

type initialModel struct {
	profile   store.ModelProfile
	placement string
}

func bootstrapModels(cfg config.ModelsConfig) ([]initialModel, error) {
	var initial []initialModel
	for _, role := range []string{"summarizer", "embeddings"} {
		c := cfg.Summarizer
		if role == "embeddings" {
			c = cfg.Embeddings
		}
		var ids []string
		if c.ActiveProfile != "" {
			ids = append(ids, c.ActiveProfile)
		} else if len(c.FallbackProfiles) > 0 {
			return nil, fmt.Errorf("models.%s needs active_profile before fallback_profiles", role)
		}
		ids = append(ids, c.FallbackProfiles...)
		selected := len(ids)
		for _, id := range slices.Sorted(maps.Keys(c.Profiles)) {
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		for i, id := range ids {
			pc, ok := c.Profiles[id]
			if !ok || strings.TrimSpace(id) == "" || strings.TrimSpace(pc.Model) == "" {
				return nil, fmt.Errorf("models.%s needs a profile %q with a model ID", role, id)
			}
			if slices.Contains(ids[:i], id) {
				return nil, fmt.Errorf("models.%s lists %q more than once", role, id)
			}
			endpoint, err := models.Endpoint(role, pc.Adapter, pc.Endpoint)
			if err != nil {
				return nil, fmt.Errorf("models.%s.profiles.%s: %w", role, id, err)
			}
			opts := map[string]any{}
			maps.Copy(opts, pc.Options)
			if pc.Limits != nil {
				if _, exists := opts["limits"]; exists {
					return nil, fmt.Errorf("models.%s.profiles.%s: provide limits only once", role, id)
				}
				opts["limits"] = pc.Limits
			}
			if raw, ok := opts["limits"]; ok {
				if err := store.ValidateModelLimits(role, raw); err != nil {
					return nil, fmt.Errorf("models.%s.profiles.%s: %w", role, id, err)
				}
			}
			if role == "summarizer" && len(pc.Modalities) > 0 {
				opts["modalities"] = pc.Modalities
			}
			if _, exists := opts["api_key"]; exists {
				return nil, fmt.Errorf("models.%s.profiles.%s: set api_key directly on the profile, outside options", role, id)
			}
			if pc.APIKeyEnv != "" {
				opts["api_key_env"] = pc.APIKeyEnv
			}
			if pc.APIKey != "" {
				if _, exists := opts["api_key_env"]; exists {
					return nil, fmt.Errorf("models.%s.profiles.%s: choose either api_key or api_key_env", role, id)
				}
				if !config.ValidModelAPIKey(pc.APIKey) {
					return nil, fmt.Errorf("models.%s.profiles.%s: invalid api_key", role, id)
				}
				opts["api_key"] = pc.APIKey
			}
			placement := "saved"
			if i < selected {
				placement = "fallback"
				if i == 0 {
					placement = "primary"
				}
			}
			initial = append(initial, initialModel{store.ModelProfile{
				Role: role, ProfileID: id, Adapter: pc.Adapter, Endpoint: endpoint,
				ModelID: strings.TrimSpace(pc.Model), ModelRevision: pc.Revision, Options: opts, Approved: true,
			}, placement})
		}
	}
	return initial, nil
}
