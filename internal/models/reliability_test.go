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
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func visionFixture(endpoint string) store.ModelProfile {
	return store.ModelProfile{
		Role: "summarizer", ModelID: "local-vision", ProfileRowID: 1, Approved: true,
		Endpoint: endpoint, Adapter: "openai_chat", Options: map[string]any{"modalities": []string{"text", "image"}},
	}
}

func previewJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := jpeg.Encode(&out, image.NewGray(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestVisionImageCorrection(t *testing.T) {
	for _, status := range []int{400, 413, 422} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			c := NewClient()
			original := previewJPEG(t, 1280, 30)
			untouched := bytes.Clone(original)
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Tokens   int                                 `json:"max_tokens"`
					Messages []struct{ Content json.RawMessage } `json:"messages"`
				}
				if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) != 2 || req.Tokens != 4096 {
					t.Error("missing prompt or incorrect page token cap")
					w.WriteHeader(500)
					return
				}
				var content []struct {
					ImageURL struct{ URL string } `json:"image_url"`
				}
				if json.Unmarshal(req.Messages[1].Content, &content) != nil || len(content) != 2 {
					t.Error("bad page image content")
					w.WriteHeader(500)
					return
				}
				data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(content[1].ImageURL.URL, "data:image/jpeg;base64,"))
				if err != nil {
					t.Error(err)
				}
				switch calls.Add(1) {
				case 1:
					if !bytes.Equal(data, original) {
						t.Error("initial request changed the image")
					}
					http.Error(w, "private body", status)
				case 2:
					img, err := jpeg.Decode(bytes.NewReader(data))
					if err != nil {
						t.Error(err)
						w.WriteHeader(500)
						return
					}
					bounds := img.Bounds()
					if bounds.Dx() != 768 || bounds.Dy() != 128 {
						t.Errorf("unexpected corrected bounds %v", bounds)
					}
					edge, _, _, _ := img.At(384, 32).RGBA()
					center, _, _, _ := img.At(384, 64).RGBA()
					if edge < 48000 || center > 15000 {
						t.Error("did not preserve the narrow image on white padding")
					}
					fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"{\"summary\":\"test\"}\n---TRANSCRIPT---\ntext"}}],"usage":{"prompt_tokens":120,"completion_tokens":42}}`)
				default:
					t.Error("more than one correction")
					w.WriteHeader(500)
				}
			}))
			defer server.Close()
			p := visionFixture(server.URL)
			p.Options["limits"] = map[string]any{"pdf_tokens": 4096}
			answer, err := c.AnalyzePDF(t.Context(), p, original)
			if err != nil || answer.Transcript != "text" || calls.Load() != 2 || !bytes.Equal(untouched, original) {
				t.Fatalf("answer=%+v err=%v calls=%d", answer, err, calls.Load())
			}
			if h, ok := c.GetHealth(1); !ok || h.Status != "healthy" {
				t.Fatal(h)
			}
			if len(c.Diagnostics()) != 2 {
				t.Fatalf("expected both attempts, got %d", len(c.Diagnostics()))
			}
			for _, d := range c.Diagnostics() {
				if d.Corrected {
					if d.HTTPStatus != 200 || d.FinishReason != "stop" || d.PromptTokens != 120 || d.CompletionTokens != 42 {
						t.Fatal(d)
					}
				} else if d.HTTPStatus != status {
					t.Fatal(d)
				}
			}
		})
	}
}

func TestChatRejectionsAndBackoff(t *testing.T) {
	input := previewJPEG(t, 16, 32)
	for _, tc := range []struct {
		status int
		image  []byte
		code   string
		retry  bool
		after  time.Duration
		calls  int32
	}{
		{400, input, "model_rejected", false, 0, 2},
		{400, nil, "model_rejected", false, 0, 1},
		{422, []byte("invalid JPEG"), "model_rejected", false, 0, 1},
		{401, input, "model_auth", false, 0, 1},
		{403, input, "model_auth", false, 0, 1},
		{404, input, "model_rejected", false, 0, 1},
		{408, input, "model_timeout", true, 0, 1},
		{429, input, "model_rate_limit", true, 75 * time.Second, 1},
		{500, input, "model_server", true, 0, 1},
		{503, input, "model_server", true, 75 * time.Second, 1},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", "75")
				http.Error(w, "private body", tc.status)
			}))
			defer server.Close()
			c := NewClient()
			got, err := c.ChatComplete(t.Context(), visionFixture(server.URL), "system", "private input", tc.image, 400)
			if got != "" || ErrorCode(err) != tc.code || Retryable(err) != tc.retry || RetryAfter(err) != tc.after || calls.Load() != tc.calls {
				t.Fatalf("got=%q, err=%v, retry=%v, after=%v, calls=%d", got, err, Retryable(err), RetryAfter(err), calls.Load())
			}
			h, _ := c.GetHealth(1)
			logged, _ := json.Marshal(c.Diagnostics())
			if strings.Contains(fmt.Sprint(h.LastError, err, string(logged)), "private") {
				t.Fatal("provider content escaped into errors or diagnostics")
			}
		})
	}
	if retryDelay("99999999") != 15*time.Minute || retryDelay("-10") != 0 || retryDelay("no") != 0 {
		t.Fatal("unexpected Retry-After bounds")
	}
	date := time.Now().UTC().Add(time.Minute).Format(http.TimeFormat)
	if d := retryDelay(date); d < 55*time.Second || d > time.Minute {
		t.Fatal(d)
	}
}

func TestVisionInvalidOutputIsNotHealthy(t *testing.T) {
	for _, tc := range []struct{ body, code string }{
		{`{"choices":[{"finish_reason":"length","message":{"content":"{\"summary\":\"private summary\"}\n---TRANSCRIPT---\nprivate text"}}]}`, "model_truncated"},
		{`{"choices":[{"finish_reason":"private response","message":{"content":"private unstructured output"}}]}`, "model_response"},
		{`{"choices":[{"finish_reason":"content_filter","message":{"content":""}}]}`, "model_rejected"},
		{`{"choices":[{"message":{"content":"private truncated payload`, "model_response"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			c := NewClient()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, tc.body) }))
			defer server.Close()
			result, err := c.AnalyzePDF(t.Context(), visionFixture(server.URL), []byte("page"))
			if ErrorCode(err) != tc.code || Retryable(err) || result.Transcript != "" {
				t.Fatal(result, err)
			}
			h, ok := c.GetHealth(1)
			logged, _ := json.Marshal(c.Diagnostics())
			if !ok || h.Status != "degraded" || strings.Contains(fmt.Sprint(h.LastError, err, string(logged)), "private") {
				t.Fatal("invalid output leaked or was marked healthy")
			}
		})
	}
}

func TestVisionDeadlineAndSanitizedTransport(t *testing.T) {
	c := NewClient()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			t.Error("client did not abandon the timed-out request")
		}
	}))
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, err := c.AnalyzePDF(ctx, visionFixture(s.URL), []byte("fixture"))
	h, ok := c.GetHealth(1)
	if !errors.Is(err, context.DeadlineExceeded) || !Retryable(err) || !ok || h.Status != "offline" || ErrorCode(err) != "model_timeout" {
		t.Fatalf("timeout not recorded: %v %+v", err, h)
	}
	s.Close()
	_, err = c.ChatComplete(t.Context(), visionFixture(s.URL+"/private-endpoint"), "", "private input", nil, 400)
	if ErrorCode(err) != "model_network" || !Retryable(err) || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
}

func TestCuratorUsesConfiguredTokensAndValidatesResponses(t *testing.T) {
	c := NewClient()
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Tokens int `json:"max_tokens"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Tokens != 1024 {
			t.Error("wrong curator token limit")
		}
		switch calls.Add(1) {
		case 1:
			fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"recommendations\":[{\"group_id\":\"A\",\"action\":\"extract_titles\",\"reason\":\"test\"}]}"}}]}`)
		case 2:
			fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"recommendations\":null}"}}]}`)
		default:
			fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"recommendations\":[{\"group_id\":42}]}"}}]}`)
		}
	}))
	defer s.Close()
	p := visionFixture(s.URL)
	p.Options["limits"] = map[string]any{"curator_tokens": 1024}
	recs, err := c.Curate(t.Context(), p, "instructions", "groups")
	if err != nil || len(recs) != 1 || recs[0].GroupID != "A" || recs[0].Action != "extract_titles" {
		t.Fatal(recs, err)
	}
	for range 2 {
		recs, err = c.Curate(t.Context(), p, "instructions", "groups")
		if ErrorCode(err) != "model_response" || len(recs) > 0 || c.Diagnostics()[0].ErrorCode != "model_response" {
			t.Fatalf("invalid output accepted: %v %v", recs, err)
		}
	}
}

func TestVisionSlotDeadlineIsLocal(t *testing.T) {
	c := NewClient()
	p := visionFixture("http://example.invalid")
	p.Options["limits"] = map[string]any{"vision_concurrency": 1}
	release, err := c.acquireVision(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err = c.AnalyzePDF(ctx, p, []byte("page"))
	if ErrorCode(err) != "model_busy" || !Retryable(err) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if len(c.AllHealth()) != 0 || len(c.Diagnostics()) != 1 || c.Diagnostics()[0].HTTPStatus != 0 || c.Diagnostics()[0].ErrorCode != "model_busy" {
		t.Fatalf("local wait was reported as provider failure: %+v %+v", c.AllHealth(), c.Diagnostics())
	}
}

func TestEmbeddingStatusPreservesBatchIsolation(t *testing.T) {
	c := NewClient()
	var status atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "private", int(status.Load()))
	}))
	defer s.Close()
	p := store.ModelProfile{Role: "embeddings", ProfileRowID: 2, Adapter: "openai_embeddings", Endpoint: s.URL}
	for _, code := range []int{400, 401, 413, 422, 429, 503} {
		status.Store(int32(code))
		_, err := c.Embed(t.Context(), p, []string{"private input"}, "document")
		split := code == 400 || code == 413 || code == 422
		if errors.Is(err, ErrBatchRejected) != split || Retryable(err) != (code == 429 || code == 503) {
			t.Fatalf("HTTP %d: %v", code, err)
		}
	}
	t.Setenv("CYBERDATA_MODEL_MISSING", "")
	p.Options = map[string]any{"api_key_env": "CYBERDATA_MODEL_MISSING"}
	_, err := c.Embed(t.Context(), p, []string{"sample"}, "query")
	if ErrorCode(err) != "model_auth" || Retryable(err) || errors.Is(err, ErrBatchRejected) {
		t.Fatal(err)
	}
}

func TestChatProfileDeadline(t *testing.T) {
	c := NewClient()
	for _, seconds := range []int{0, 5, 150} {
		p := visionFixture("http://127.0.0.1:1")
		want := 120 * time.Second
		if seconds != 0 {
			p.Options["limits"] = map[string]any{"timeout_seconds": seconds}
			want = time.Duration(seconds) * time.Second
		}
		ctx := WithRequest(t.Context(), RequestInfo{Authorize: func(ctx context.Context) error {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > want || time.Until(deadline) < want-time.Second || (c.httpClient.Timeout > 0 && c.httpClient.Timeout < want) {
				t.Errorf("dispatch budget %v, HTTP cap %v, requested %v", time.Until(deadline), c.httpClient.Timeout, want)
			}
			return store.ErrRevisionConflict
		}})
		if _, err := c.ChatComplete(ctx, p, "", "", nil, 400); !errors.Is(err, store.ErrRevisionConflict) {
			t.Fatalf("unexpected request after revocation: %v", err)
		}
	}
}

func TestModelAPIKey(t *testing.T) {
	const key = "test-only-token"
	t.Setenv("CYBERDATA_MODEL_TEST", key)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("missing or incorrect bearer token")
		}
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(key)) || strings.Contains(r.RequestURI, key) {
			t.Error("token outside Authorization header")
		}
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprintf(w, `{"data":[{"id":"model"},{"id":"echo-%s"}]}`, key)
		case "/v1/chat/completions":
			io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
		case "/v1/embeddings":
			io.WriteString(w, `{"data":[{"embedding":[1,2]}]}`)
		case "/v2/embed":
			http.Error(w, key, http.StatusUnauthorized)
		case "/redirect":
			http.Redirect(w, r, "/unexpected", http.StatusTemporaryRedirect)
		default:
			t.Error("unexpected request")
		}
	}))
	defer s.Close()
	for _, options := range []map[string]any{{"api_key": key}, {"api_key_env": "CYBERDATA_MODEL_TEST"}} {
		c := NewClient()
		p := visionFixture(s.URL + "/v1/chat/completions")
		p.Options = options
		ids, err := c.Discover(t.Context(), p)
		if err != nil || len(ids) != 1 || ids[0] != "model" {
			t.Fatalf("discovery: %v %v", ids, err)
		}
		if got, err := c.ChatComplete(t.Context(), p, "", "test", nil, 10); err != nil || got != "ok" {
			t.Fatalf("chat: %s %v", got, err)
		}
		p.Role, p.Adapter, p.Endpoint = "embeddings", "openai_embeddings", s.URL+"/v1/embeddings"
		if _, err := c.Embed(t.Context(), p, []string{"test"}, "query"); err != nil {
			t.Fatal(err)
		}
		p.Adapter, p.Endpoint = "nemotron_v2", s.URL+"/v2/embed"
		_, err = c.Embed(t.Context(), p, []string{"test"}, "query")
		if ErrorCode(err) != "model_auth" || strings.Contains(fmt.Sprint(err, c.AllHealth(), c.Diagnostics()), key) {
			t.Error("expected redacted authentication failure")
		}
		p.Endpoint = s.URL + "/redirect"
		if _, err := c.Embed(t.Context(), p, []string{"test"}, "query"); err == nil {
			t.Error("accepted redirect")
		}
	}
}
