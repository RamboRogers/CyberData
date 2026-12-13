// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package models

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/RamboRogers/cyberdata/internal/store"
)

type HealthSnapshot struct {
	ProfileRowID int64  `json:"profile_rowid"`
	Role         string `json:"role"`
	ModelID      string `json:"model_id"`
	Endpoint     string `json:"endpoint"`
	Status       string `json:"status"` // 'healthy' | 'degraded' | 'offline' | 'untested'
	LatencyMs    int64  `json:"latency_ms"`
	Dimensions   int    `json:"dimensions,omitempty"`
	LastCheckAt  int64  `json:"last_check_at"`
	LastError    string `json:"last_error,omitempty"`
}

type Client struct {
	httpClient *http.Client
	mu         sync.RWMutex
	health     map[int64]HealthSnapshot
}

func NewClient() *Client {
	return &Client{
		httpClient: &http.Client{
			Timeout: 90 * time.Second,
			// Disallow arbitrary cross-host redirects per TECH.md
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		health: map[int64]HealthSnapshot{},
	}
}

func (c *Client) GetHealth(profileRowID int64) (HealthSnapshot, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	h, ok := c.health[profileRowID]
	return h, ok
}

func (c *Client) AllHealth() []HealthSnapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]HealthSnapshot, 0, len(c.health))
	for _, h := range c.health {
		out = append(out, h)
	}
	return out
}

func (c *Client) recordHealth(p store.ModelProfile, ok bool, latMs int64, dims int, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	snap := HealthSnapshot{
		ProfileRowID: p.ProfileRowID,
		Role:         p.Role,
		ModelID:      p.ModelID,
		Endpoint:     p.Endpoint,
		LatencyMs:    latMs,
		Dimensions:   dims,
		LastCheckAt:  store.NowMs(),
	}
	if ok {
		snap.Status = "healthy"
	} else {
		snap.Status = "offline"
		if errors.Is(err, ErrBatchRejected) {
			snap.Status = "degraded"
		}
		if err != nil {
			snap.LastError = truncateErr(err.Error())
		}
	}
	c.health[p.ProfileRowID] = snap
}

func resolveAPIKey(p store.ModelProfile) string {
	if envName, ok := p.Options["api_key_env"].(string); ok && envName != "" {
		return os.Getenv(envName)
	}
	return ""
}

// ErrBatchRejected distinguishes input/shape failures that can be isolated
// by splitting a batch from outages, rate limits and authentication errors.
var ErrBatchRejected = errors.New("provider rejected input or returned invalid vectors")

func (c *Client) doJSON(ctx context.Context, p store.ModelProfile, body any) ([]byte, int64, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key := resolveAPIKey(p); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	start := time.Now()
	resp, err := c.httpClient.Do(req)
	latMs := time.Since(start).Milliseconds()
	if err != nil {
		return nil, latMs, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return nil, latMs, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Error bodies can echo private excerpts or filenames.
		switch resp.StatusCode {
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
			return nil, latMs, fmt.Errorf("provider HTTP %d: %w", resp.StatusCode, ErrBatchRejected)
		}
		return nil, latMs, fmt.Errorf("provider HTTP %d", resp.StatusCode)
	}
	return respBytes, latMs, nil
}

// --- Embeddings ---

// Embed calls either `nemotron_v2` (/v2/embed) or `openai_embeddings` (/v1/embeddings).
// inputType should be "document" or "query".
func (c *Client) Embed(ctx context.Context, p store.ModelProfile, texts []string, inputType string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	if p.Role != "embeddings" {
		return nil, errors.New("profile is not an embeddings profile")
	}

	var reqBody map[string]any
	switch p.Adapter {
	case "nemotron_v2":
		if inputType != "query" {
			inputType = "document"
		}
		reqBody = map[string]any{
			"model":           p.ModelID,
			"texts":           texts,
			"input_type":      inputType,
			"embedding_types": []string{"float"},
		}
	case "openai_embeddings":
		reqBody = map[string]any{
			"model": p.ModelID,
			"input": texts,
		}
	default:
		return nil, fmt.Errorf("unsupported embeddings adapter: %s", p.Adapter)
	}

	respBytes, latMs, err := c.doJSON(ctx, p, reqBody)
	if err != nil {
		c.recordHealth(p, false, latMs, 0, err)
		return nil, err
	}

	var vecs [][]float32
	switch p.Adapter {
	case "nemotron_v2":
		var parsed struct {
			Embeddings struct {
				Float [][]float32 `json:"float"`
			} `json:"embeddings"`
			Data []struct {
				Embedding []float32 `json:"embedding"`
			} `json:"data"`
		}
		if err := json.Unmarshal(respBytes, &parsed); err != nil {
			c.recordHealth(p, false, latMs, 0, err)
			return nil, fmt.Errorf("parse nemotron_v2 response: %w", err)
		}
		if len(parsed.Embeddings.Float) > 0 {
			vecs = parsed.Embeddings.Float
		} else if len(parsed.Data) > 0 {
			vecs = make([][]float32, len(parsed.Data))
			for i, d := range parsed.Data {
				vecs[i] = d.Embedding
			}
		}
	case "openai_embeddings":
		var parsed struct {
			Data []struct {
				Index     int       `json:"index"`
				Embedding []float32 `json:"embedding"`
			} `json:"data"`
		}
		if err := json.Unmarshal(respBytes, &parsed); err != nil {
			c.recordHealth(p, false, latMs, 0, err)
			return nil, fmt.Errorf("parse openai_embeddings response: %w", err)
		}
		vecs = make([][]float32, len(parsed.Data))
		for _, d := range parsed.Data {
			if d.Index >= 0 && d.Index < len(vecs) {
				vecs[d.Index] = d.Embedding
			}
		}
	}

	if len(vecs) != len(texts) {
		err := fmt.Errorf("%w: got %d vectors, want %d", ErrBatchRejected, len(vecs), len(texts))
		c.recordHealth(p, false, latMs, 0, err)
		return nil, err
	}
	dims := len(vecs[0])
	if dims == 0 {
		err := fmt.Errorf("%w: zero-dimension embedding", ErrBatchRejected)
		c.recordHealth(p, false, latMs, 0, err)
		return nil, err
	}
	for i, v := range vecs {
		if len(v) != dims {
			err := fmt.Errorf("%w: inconsistent dimensions at index %d: %d vs %d", ErrBatchRejected, i, len(v), dims)
			c.recordHealth(p, false, latMs, 0, err)
			return nil, err
		}
		if _, err := store.NormalizeFloat32(v); err != nil {
			bad := fmt.Errorf("%w: invalid vector at index %d: %v", ErrBatchRejected, i, err)
			c.recordHealth(p, false, latMs, 0, bad)
			return nil, bad
		}
	}
	c.recordHealth(p, true, latMs, dims, nil)
	return vecs, nil
}

// --- Chat / VLM Summarizer & Curator ---

type ChatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

func (c *Client) ChatComplete(ctx context.Context, p store.ModelProfile, systemPrompt, userText string, imageJPEG []byte, maxTokens int) (string, error) {
	if p.Role != "summarizer" {
		return "", errors.New("profile is not a summarizer profile")
	}
	if maxTokens <= 0 {
		maxTokens = 512
	}

	var userContent any = userText
	if len(imageJPEG) > 0 && SupportsVision(p) {
		b64 := base64.StdEncoding.EncodeToString(imageJPEG)
		userContent = []map[string]any{
			{"type": "text", "text": userText},
			{"type": "image_url", "image_url": map[string]string{
				"url": "data:image/jpeg;base64," + b64,
			}},
		}
	}

	reqBody := map[string]any{
		"model": p.ModelID,
		"messages": []ChatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: userContent},
		},
		"max_tokens":  maxTokens,
		"temperature": 0.1,
	}

	// Support disabling thinking on reasoning models (e.g., Qwen4 TensorFold) for fast, crisp structured outputs.
	if extra, ok := p.Options["chat_template_kwargs"].(map[string]any); ok {
		reqBody["chat_template_kwargs"] = extra
	} else if _, hasThink := p.Options["enable_thinking"]; !hasThink {
		// Default to enable_thinking:false when profile targets Qwen/TensorFold for deterministic JSON speed
		if strings.Contains(strings.ToLower(p.ModelID), "qwen") {
			reqBody["chat_template_kwargs"] = map[string]any{"enable_thinking": false}
		}
	}

	respBytes, latMs, err := c.doJSON(ctx, p, reqBody)
	if err != nil {
		c.recordHealth(p, false, latMs, 0, err)
		return "", err
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		c.recordHealth(p, false, latMs, 0, err)
		return "", fmt.Errorf("parse chat completion: %w", err)
	}
	if len(parsed.Choices) == 0 {
		err := errors.New("chat completion returned no choices")
		c.recordHealth(p, false, latMs, 0, err)
		return "", err
	}
	content := strings.TrimSpace(parsed.Choices[0].Message.Content)
	if content == "" {
		err := errors.New("chat completion returned empty text")
		c.recordHealth(p, false, latMs, 0, err)
		return "", err
	}
	c.recordHealth(p, true, latMs, 0, nil)
	return content, nil
}

func SupportsVision(p store.ModelProfile) bool {
	mods, ok := p.Options["modalities"]
	if !ok {
		return false
	}
	switch v := mods.(type) {
	case []any:
		for _, m := range v {
			if s, ok := m.(string); ok && strings.EqualFold(s, "image") {
				return true
			}
		}
	case []string:
		for _, s := range v {
			if strings.EqualFold(s, "image") {
				return true
			}
		}
	}
	return false
}

// TestProfile runs a strictly synthetic probe (never user files) to validate endpoint, model, and vector dimensions.
type TestResult struct {
	OK         bool   `json:"ok"`
	Role       string `json:"role"`
	ModelID    string `json:"model_id"`
	LatencyMs  int64  `json:"latency_ms"`
	Dimensions int    `json:"dimensions,omitempty"`
	Detail     string `json:"detail"`
}

func (c *Client) TestProfile(ctx context.Context, p store.ModelProfile) TestResult {
	start := time.Now()
	if p.Role == "embeddings" {
		vecs, err := c.Embed(ctx, p, []string{"CyberData synthetic embedding probe"}, "query")
		lat := time.Since(start).Milliseconds()
		if err != nil {
			return TestResult{OK: false, Role: p.Role, ModelID: p.ModelID, LatencyMs: lat, Detail: truncateErr(err.Error())}
		}
		return TestResult{
			OK:         true,
			Role:       p.Role,
			ModelID:    p.ModelID,
			LatencyMs:  lat,
			Dimensions: len(vecs[0]),
			Detail:     fmt.Sprintf("Verified %d-dim L2-normalizable vector via %s", len(vecs[0]), p.Adapter),
		}
	}

	reply, err := c.ChatComplete(ctx, p, "You are a synthetic health probe. Follow instructions briefly.", "Reply with exactly: READY", nil, 32)
	lat := time.Since(start).Milliseconds()
	if err != nil {
		return TestResult{OK: false, Role: p.Role, ModelID: p.ModelID, LatencyMs: lat, Detail: truncateErr(err.Error())}
	}
	return TestResult{
		OK:        true,
		Role:      p.Role,
		ModelID:   p.ModelID,
		LatencyMs: lat,
		Detail:    fmt.Sprintf("Verified chat completion (%q)", truncateErr(reply)),
	}
}

// ExtractJSONObject strips optional markdown code fences and extracts the first top-level JSON object or array.
func ExtractJSONObject(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "```json"); idx >= 0 {
		s = s[idx+7:]
		if end := strings.Index(s, "```"); end >= 0 {
			s = s[:end]
		}
	} else if idx := strings.Index(s, "```"); idx >= 0 {
		s = s[idx+3:]
		if end := strings.Index(s, "```"); end >= 0 {
			s = s[:end]
		}
	}
	s = strings.TrimSpace(s)
	// Strip <think>...</think> blocks if any model emitted reasoning tags
	if endThink := strings.Index(s, "</think>"); endThink >= 0 {
		s = strings.TrimSpace(s[endThink+8:])
	}
	startObj := strings.IndexByte(s, '{')
	endObj := strings.LastIndexByte(s, '}')
	if startObj >= 0 && endObj > startObj {
		return s[startObj : endObj+1]
	}
	return s
}

func truncateErr(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 220 {
		return s[:220] + "..."
	}
	return s
}
