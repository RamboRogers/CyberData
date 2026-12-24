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
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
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
	RetryAt      int64  `json:"retry_at,omitempty"`
	LastError    string `json:"last_error,omitempty"`
}

type Client struct {
	httpClient  *http.Client
	mu          sync.RWMutex
	health      map[int64]HealthSnapshot
	deleted     map[int64]bool
	vision      visionPool
	diagnostics []Diagnostic
}

func NewClient() *Client {
	return &Client{
		httpClient: &http.Client{
			// Each provider call uses its own bounded context.
			// Disallow arbitrary cross-host redirects per TECH.md
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		health:  map[int64]HealthSnapshot{},
		deleted: map[int64]bool{},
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
	// Unsaved test drafts, local access decisions and caller cancellations
	// say nothing about the availability of a saved connection.
	if p.ProfileRowID == 0 || errors.Is(err, context.Canceled) || ErrorCode(err) == "model_policy" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// A delayed completion must not reintroduce a removed endpoint.
	if c.deleted[p.ProfileRowID] {
		return
	}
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
		if delay := RetryAfter(err); delay > 0 {
			snap.RetryAt = snap.LastCheckAt + delay.Milliseconds()
		}
		if !Retryable(err) {
			snap.Status = "degraded"
		}
		if err != nil {
			snap.LastError = truncateErr(err.Error())
		}
	}
	c.health[p.ProfileRowID] = snap
}

func (c *Client) ForgetHealth(id int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.health, id)
	c.deleted[id] = true
}

func authorize(req *http.Request, p store.ModelProfile) error {
	key, _ := p.Options["api_key"].(string)
	if envName, _ := p.Options["api_key_env"].(string); envName != "" {
		if key != "" {
			return errors.New("choose either an API key or an environment variable")
		}
		key = os.Getenv(envName)
		if key == "" {
			return fmt.Errorf("set %s in the CyberData service environment and restart the service", envName)
		}
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	return nil
}

// Discover lists server IDs only. The operator still chooses and tests the
// appropriate model because a listing does not establish its capabilities.
func (c *Client) Discover(ctx context.Context, p store.ModelProfile) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.Endpoint, nil)
	if err != nil {
		return nil, errors.New("check the model server URL")
	}
	path := strings.TrimRight(req.URL.Path, "/")
	base := ""
	for _, suffix := range []string{"/v1/chat/completions", "/v1/embeddings", "/v2/embed", "/v1"} {
		if strings.HasSuffix(path, suffix) {
			base = strings.TrimSuffix(path, suffix)
			break
		}
	}
	req.URL.Path, req.URL.RawPath = base+"/v1/models", ""
	if err := authorize(req, p); err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, errors.New("could not reach the server. Check the address and that the server is running")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("model list returned HTTP %d. Check the server and API key or enter a model ID manually", resp.StatusCode)
	}
	var result struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&result) != nil {
		return nil, errors.New("server did not return an OpenAI model list. Enter a model ID manually")
	}
	var ids []string
	key := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	for _, m := range result.Data {
		id := strings.TrimSpace(m.ID)
		if id != "" && len(id) <= 512 && (key == "" || !strings.Contains(id, key)) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, errors.New("no model IDs found. Load a model on the server or enter its ID manually")
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// ErrBatchRejected distinguishes input/shape failures that can be isolated
// by splitting a batch from outages, rate limits and authentication errors.
var ErrBatchRejected = errors.New("provider rejected input or returned invalid vectors")

func doJSON(ctx context.Context, client *http.Client, p store.ModelProfile, body any, d *Diagnostic) ([]byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, &providerError{code: "model_rejected", message: "invalid model request options"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, &providerError{code: "model_rejected", message: "check the model server URL"}
	}
	req.Header.Set("Content-Type", "application/json")
	if err := authorize(req, p); err != nil {
		return nil, &providerError{code: "model_auth", message: err.Error()}
	}
	// A grant may change while waiting for a vision slot or correcting a
	// rejected image. Revalidate immediately before each network dispatch.
	if err := checkDispatch(ctx); err != nil {
		return nil, err
	}
	start := time.Now()
	defer func() { d.LatencyMs = time.Since(start).Milliseconds() }()
	resp, err := client.Do(req)
	if err != nil {
		return nil, transportError(err)
	}
	defer resp.Body.Close()
	d.HTTPStatus = resp.StatusCode
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Error bodies can echo private excerpts or filenames.
		return nil, statusError(resp, p.Role == "embeddings")
	}
	const maxResponse = 16 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, transportError(err)
	}
	if len(data) > maxResponse {
		return nil, &providerError{code: "model_response", message: "model response exceeds the size limit"}
	}
	return data, nil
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

	ctx, cancel := context.WithTimeout(ctx, time.Duration(p.Limits().TimeoutSeconds)*time.Second)
	defer cancel()
	var d Diagnostic
	respBytes, err := doJSON(ctx, c.httpClient, p, reqBody, &d)
	latMs := d.LatencyMs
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
			failure := &providerError{code: "model_response", message: "invalid nemotron_v2 response"}
			c.recordHealth(p, false, latMs, 0, failure)
			return nil, failure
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
			failure := &providerError{code: "model_response", message: "invalid openai_embeddings response"}
			c.recordHealth(p, false, latMs, 0, failure)
			return nil, failure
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

// The server may still answer successfully after its model has changed.
// Surface this on the profile itself instead of displaying a healthy test
// while the index rejects every vector.
func (c *Client) CheckDimensions(p store.ModelProfile, got, expected int) error {
	if got == expected {
		return nil
	}
	err := fmt.Errorf("%w: server returned %d, index expects %d. Restore the original model or add a new profile to build a separate index", store.ErrDimMismatch, got, expected)
	c.recordHealth(p, false, 0, got, err)
	return err
}

// --- Chat / VLM Summarizer & Curator ---

type ChatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

func (c *Client) ChatComplete(ctx context.Context, p store.ModelProfile, systemPrompt, userText string, imageJPEG []byte, maxTokens int) (string, error) {
	return c.chat(ctx, c.httpClient, p, systemPrompt, userText, imageJPEG, maxTokens, nil)
}

// The private PDF path supplies a restricted transport and a response
// validator. All image requests share the same concurrency pool and the
// same timeout, including the one allowed image correction.
func (c *Client) chat(ctx context.Context, client *http.Client, p store.ModelProfile, systemPrompt, userText string, imageJPEG []byte, maxTokens int, validate func(string) error) (string, error) {
	if p.Role != "summarizer" {
		return "", &providerError{code: "model_rejected", message: "choose a summarizer profile"}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(p.Limits().TimeoutSeconds)*time.Second)
	defer cancel()
	if len(imageJPEG) > 0 {
		if !SupportsVision(p) {
			return "", &providerError{code: "model_policy", message: "choose a model with image support"}
		}
		waiting := time.Now()
		release, err := c.acquireVision(ctx, p)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				err = &providerError{code: "model_busy", message: "timed out waiting for a vision slot", cause: context.DeadlineExceeded}
				c.recordDiagnostic(ctx, p, Diagnostic{LatencyMs: time.Since(waiting).Milliseconds()}, err)
			}
			return "", err
		}
		defer release()
	}
	if maxTokens <= 0 {
		maxTokens = p.Limits().SummaryTokens
	}
	for corrected := false; ; corrected = true {
		d := Diagnostic{Corrected: corrected}
		body := chatRequest(p, systemPrompt, userText, imageJPEG, maxTokens)
		raw, err := doJSON(ctx, client, p, body, &d)
		var text string
		if err == nil {
			text, err = parseChat(raw, &d)
		}
		if err == nil && validate != nil {
			err = validate(text)
		}
		c.recordDiagnostic(ctx, p, d, err)
		if err != nil && !corrected && len(imageJPEG) > 0 && ctx.Err() == nil {
			switch d.HTTPStatus {
			case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
				if normalized := normalizedJPEG(imageJPEG); normalized != nil {
					imageJPEG = normalized
					continue
				}
			}
		}
		c.recordHealth(p, err == nil, d.LatencyMs, 0, err)
		if err != nil {
			return "", err
		}
		return text, nil
	}
}

func chatRequest(p store.ModelProfile, systemPrompt, userText string, imageJPEG []byte, maxTokens int) map[string]any {
	var userContent any = userText
	if len(imageJPEG) > 0 {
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

	return reqBody
}

func parseChat(raw []byte, d *Diagnostic) (string, error) {
	var response struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			Prompt     int `json:"prompt_tokens"`
			Completion int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(raw, &response) != nil {
		return "", &providerError{code: "model_response", message: "invalid chat response. Check the model and API format"}
	}
	d.PromptTokens, d.CompletionTokens = max(0, response.Usage.Prompt), max(0, response.Usage.Completion)
	if len(response.Choices) == 0 {
		return "", &providerError{code: "model_response", message: "chat completion returned no choices"}
	}
	choice := response.Choices[0]
	d.FinishReason = choice.FinishReason
	switch choice.FinishReason {
	case "length", "max_tokens", "max_output_tokens":
		// A syntactically valid transcript may still end midway through a page.
		return "", &providerError{code: "model_truncated", message: "model reached its output limit. Increase the output tokens and retry"}
	case "content_filter":
		return "", &providerError{code: "model_rejected", message: "model filtered the requested output"}
	}
	text := strings.TrimSpace(choice.Message.Content)
	if text == "" {
		return "", &providerError{code: "model_response", message: "chat completion returned empty text"}
	}
	return text, nil
}

type Recommendation struct {
	GroupID string `json:"group_id"`
	Action  string `json:"action"`
	Reason  string `json:"reason"`
}

// Validate structured output before recording success. The indexer still
// checks the allowed actions, group membership and current grants.
func (c *Client) Curate(ctx context.Context, p store.ModelProfile, systemPrompt, userText string) ([]Recommendation, error) {
	var result struct {
		Recommendations []Recommendation `json:"recommendations"`
	}
	_, err := c.chat(ctx, c.httpClient, p, systemPrompt, userText, nil, p.Limits().CuratorTokens, func(reply string) error {
		if json.Unmarshal([]byte(ExtractJSONObject(reply)), &result) != nil || result.Recommendations == nil {
			return &providerError{code: "model_response", message: "model returned invalid folder recommendations"}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result.Recommendations, nil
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

	detail := "Chat completion received"
	var sample bytes.Buffer
	if SupportsVision(p) {
		// A text-only request can succeed even when the server rejects images.
		_ = jpeg.Encode(&sample, image.NewGray(image.Rect(0, 0, 128, 128)), nil)
		detail = "Chat completion received with a synthetic image"
	}
	_, err := c.ChatComplete(ctx, p, "You are a synthetic health probe. Follow instructions briefly.", "Reply with exactly: READY", sample.Bytes(), 32)
	lat := time.Since(start).Milliseconds()
	if err != nil {
		return TestResult{OK: false, Role: p.Role, ModelID: p.ModelID, LatencyMs: lat, Detail: truncateErr(err.Error())}
	}
	return TestResult{
		OK:        true,
		Role:      p.Role,
		ModelID:   p.ModelID,
		LatencyMs: lat,
		Detail:    detail,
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
