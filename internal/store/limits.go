// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// ModelLimits are operational settings. Only explicit overrides are stored so
// existing installations and profiles with no overrides share the defaults.
type ModelLimits struct {
	TimeoutSeconds            int
	MaxRetries                int
	VisionConcurrency         int
	PDFPageTimeoutSeconds     int
	PDFDocumentTimeoutSeconds int
	InteractiveTimeoutSeconds int
	SummaryTokens             int
	PDFTokens                 int
	CuratorTokens             int
}

func defaultLimits() ModelLimits {
	return ModelLimits{
		TimeoutSeconds:            120,
		MaxRetries:                4,
		VisionConcurrency:         2,
		PDFPageTimeoutSeconds:     60,
		PDFDocumentTimeoutSeconds: 150,
		InteractiveTimeoutSeconds: 90,
		SummaryTokens:             400,
		PDFTokens:                 3072,
		CuratorTokens:             3072,
	}
}

func (p ModelProfile) Limits() ModelLimits {
	raw, ok := p.Options["limits"]
	if !ok {
		return defaultLimits()
	}
	limits, err := parseLimits(p.Role, raw)
	if err != nil {
		// Older profiles could contain arbitrary provider options.
		return defaultLimits()
	}
	return limits
}

func ValidateModelLimits(role string, raw any) error {
	_, err := parseLimits(role, raw)
	return err
}

func parseLimits(role string, raw any) (ModelLimits, error) {
	limits := defaultLimits()
	// JSON and persisted options decode numbers as float64. YAML uses int.
	values, ok := raw.(map[string]any)
	if !ok || values == nil {
		return limits, errors.New("provide a model limits object")
	}
	for key, rawValue := range values {
		var field *int
		var low, high int
		switch key {
		case "timeout_seconds":
			field, low, high = &limits.TimeoutSeconds, 5, 150
		case "max_retries":
			field, low, high = &limits.MaxRetries, 0, 4
		case "vision_concurrency":
			field, low, high = &limits.VisionConcurrency, 1, 4
		case "pdf_page_timeout_seconds":
			field, low, high = &limits.PDFPageTimeoutSeconds, 5, 120
		case "pdf_document_timeout_seconds":
			field, low, high = &limits.PDFDocumentTimeoutSeconds, 10, 150
		case "interactive_timeout_seconds":
			field, low, high = &limits.InteractiveTimeoutSeconds, 5, 120
		case "summary_tokens":
			field, low, high = &limits.SummaryTokens, 64, 4096
		case "pdf_tokens":
			field, low, high = &limits.PDFTokens, 128, 8192
		case "curator_tokens":
			field, low, high = &limits.CuratorTokens, 128, 8192
		default:
			return limits, errors.New("unknown model limit")
		}
		if role != "summarizer" && key != "timeout_seconds" && key != "max_retries" {
			return limits, fmt.Errorf("%s is only available for summarizers", key)
		}
		value, ok := rawValue.(int)
		if n, number := rawValue.(float64); number {
			value, ok = int(n), float64(int(n)) == n
		}
		if !ok || value < low || value > high {
			return limits, fmt.Errorf("%s must be a whole number between %d and %d", key, low, high)
		}
		*field = value
	}
	return limits, nil
}

// SetModelLimits only replaces the limits subtree, preserving identity,
// credentials, grants, fallback order and the profile's embedding generation.
func (s *Store) SetModelLimits(ctx context.Context, expectedRev, id int64, limits map[string]any, actor string) (int64, error) {
	if expectedRev <= 0 {
		return 0, errors.New("provide the current configuration revision")
	}
	return s.UpdateSettings(ctx, expectedRev, actor, "set_model_limits", fmt.Sprintf("profile:%d", id), func(tx *sql.Tx) error {
		var role string
		err := tx.QueryRowContext(ctx, "SELECT role FROM model_profiles WHERE profile_rowid=? AND approved", id).Scan(&role)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := ValidateModelLimits(role, limits); err != nil {
			return err
		}
		data, err := json.Marshal(limits)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE model_profiles
			SET options_json=json_set(options_json, '$.limits', json(?))
			WHERE profile_rowid=?`, string(data), id)
		return err
	})
}
