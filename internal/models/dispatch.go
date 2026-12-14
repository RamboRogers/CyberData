// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package models

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"sync"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

// A worker can wait behind another image or correct a rejected preview.
// Never carry an old permission check across either boundary.
type RequestInfo struct {
	Stage     string
	Page      int
	JobID     int64
	Attempt   int
	Authorize func(context.Context) error
}

type requestKey struct{}

func WithRequest(ctx context.Context, info RequestInfo) context.Context {
	return context.WithValue(ctx, requestKey{}, info)
}

func checkDispatch(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, _ := ctx.Value(requestKey{}).(RequestInfo)
	if info.Authorize != nil {
		err := info.Authorize(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	return nil
}

// Diagnostic contains only operator-selected identity, controlled categories
// and counters. No provider bodies, request URLs, file paths or prompts.
type Diagnostic struct {
	ProfileRowID     int64  `json:"profile_rowid"`
	ModelID          string `json:"model_id"`
	At               int64  `json:"at"`
	Stage            string `json:"stage"`
	JobID            int64  `json:"job_id,omitempty"`
	Attempt          int    `json:"attempt,omitempty"`
	Page             int    `json:"page,omitempty"`
	LatencyMs        int64  `json:"latency_ms"`
	HTTPStatus       int    `json:"http_status,omitempty"`
	FinishReason     string `json:"finish_reason,omitempty"`
	PromptTokens     int    `json:"prompt_tokens,omitempty"`
	CompletionTokens int    `json:"completion_tokens,omitempty"`
	ErrorCode        string `json:"error_code,omitempty"`
	Corrected        bool   `json:"corrected,omitempty"`
}

func (c *Client) recordDiagnostic(ctx context.Context, p store.ModelProfile, d Diagnostic, err error) {
	if p.ProfileRowID == 0 || errors.Is(err, context.Canceled) || errors.Is(err, store.ErrRevisionConflict) {
		return
	}
	info, _ := ctx.Value(requestKey{}).(RequestInfo)
	d.ProfileRowID, d.ModelID, d.At = p.ProfileRowID, p.ModelID, store.NowMs()
	d.Stage, d.Page, d.JobID, d.Attempt = info.Stage, info.Page, info.JobID, info.Attempt
	if d.Stage == "" {
		d.Stage = "test"
	}
	// Providers can send arbitrary strings even in metadata.
	switch d.FinishReason {
	case "", "stop", "length", "max_tokens", "max_output_tokens", "content_filter", "tool_calls", "function_call":
	default:
		d.FinishReason = "other"
	}
	if err != nil {
		d.ErrorCode = ErrorCode(err)
	}
	c.mu.Lock()
	if c.deleted[p.ProfileRowID] {
		c.mu.Unlock()
		return
	}
	const history = 40
	if len(c.diagnostics) == history {
		copy(c.diagnostics, c.diagnostics[1:])
		c.diagnostics = c.diagnostics[:history-1]
	}
	c.diagnostics = append(c.diagnostics, d)
	c.mu.Unlock()
	if err != nil {
		slog.Warn("model request failed", "profile_rowid", d.ProfileRowID, "stage", d.Stage,
			"job_id", d.JobID, "attempt", d.Attempt, "page", d.Page, "latency_ms", d.LatencyMs,
			"http_status", d.HTTPStatus, "code", d.ErrorCode, "finish_reason", d.FinishReason,
			"prompt_tokens", d.PromptTokens, "completion_tokens", d.CompletionTokens, "corrected", d.Corrected)
	}
}

func (c *Client) Diagnostics() []Diagnostic {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]Diagnostic, 0, len(c.diagnostics))
	for i := len(c.diagnostics) - 1; i >= 0; i-- {
		if d := c.diagnostics[i]; !c.deleted[d.ProfileRowID] {
			out = append(out, d)
		}
	}
	return out
}

// All image paths, including private PDF calls, share one pool. The most
// restrictive cap among active requests wins when profiles share an endpoint.
type visionPool struct {
	mu         sync.Mutex
	byEndpoint map[string]*visionSlots
}

type visionSlots struct {
	inUse   int
	limits  map[int]int
	changed chan struct{}
}

func endpointKey(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return u.Scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port) + strings.TrimRight(u.Path, "/")
}

func (c *Client) acquireVision(ctx context.Context, p store.ModelProfile) (func(), error) {
	key, limit := endpointKey(p.Endpoint), p.Limits().VisionConcurrency
	pool := &c.vision
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pool.mu.Lock()
		if pool.byEndpoint == nil {
			pool.byEndpoint = map[string]*visionSlots{}
		}
		slots := pool.byEndpoint[key]
		if slots == nil {
			slots = &visionSlots{limits: map[int]int{}, changed: make(chan struct{})}
			pool.byEndpoint[key] = slots
		}
		capacity := limit
		for active := range slots.limits {
			capacity = min(capacity, active)
		}
		if slots.inUse < capacity {
			slots.inUse++
			slots.limits[limit]++
			pool.mu.Unlock()
			return func() {
				pool.mu.Lock()
				defer pool.mu.Unlock()
				slots.inUse--
				slots.limits[limit]--
				if slots.limits[limit] == 0 {
					delete(slots.limits, limit)
				}
				close(slots.changed)
				if slots.inUse == 0 {
					delete(pool.byEndpoint, key)
				} else {
					slots.changed = make(chan struct{})
				}
			}, nil
		}
		changed := slots.changed
		pool.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-changed:
		}
	}
}
