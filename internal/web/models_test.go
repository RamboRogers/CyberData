// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/indexer"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func modelDashboard(t *testing.T) func(method, path, body string, want int) []byte {
	t.Helper()
	call, _ := openModelDashboard(t, filepath.Join(t.TempDir(), "models.db"))
	return call
}

func openModelDashboard(t *testing.T, path string) (func(method, path, body string, want int) []byte, *store.Store) {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg, mc := config.Defaults(), models.NewClient()
	s := NewServer(service.New(st, mc, indexer.NewEngine(st, mc, cfg, nil), cfg))
	mux := s.Handler()
	return func(method, path, body string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, "http://localhost:8766/api/models"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:54838"
		req.AddCookie(&http.Cookie{Name: "cyberdata_session", Value: s.sessionVal})
		req.Header.Set("X-CyberData-CSRF", s.csrfToken)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s /api/models%s returned %d, want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		if bytes.Contains(rec.Body.Bytes(), []byte("private-value")) {
			t.Fatal("disclosed API key")
		}
		return rec.Body.Bytes()
	}, st
}

func TestModelOperatorChecks(t *testing.T) {
	s := NewServer(nil)
	mux := http.NewServeMux()
	s.registerModelRoutes(mux)
	for _, route := range []struct{ method, path string }{
		{"POST", ""}, {"POST", "/discover"}, {"POST", "/test"}, {"POST", "/1/test"},
		{"POST", "/1/activate"}, {"PUT", "/chain"}, {"PUT", "/1/credentials"}, {"PUT", "/1/limits"}, {"DELETE", "/1"},
	} {
		req := httptest.NewRequest(route.method, "/api/models"+route.path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != 403 {
			t.Fatalf("%+v without operator credentials returned %d", route, rec.Code)
		}
	}
	const body = `{"role":"summarizer","adapter":"openai_chat","endpoint":"https://model.test","model_id":"chat","api_key_env":"CYBERDATA_MODEL_KEY"}`
	for _, path := range []string{"", "/discover", "/test"} {
		req := httptest.NewRequest("POST", "http://localhost:8766/api/models"+path, strings.NewReader(body))
		req.RemoteAddr = "192.0.2.1:4351"
		req.AddCookie(&http.Cookie{Name: "cyberdata_session", Value: s.sessionVal})
		req.Header.Set("X-CyberData-CSRF", s.csrfToken)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != 403 {
			t.Fatalf("remote key reference on %q returned %d", path, rec.Code)
		}
	}
}

func TestModelLimitsRoutes(t *testing.T) {
	call := modelDashboard(t)
	const draft = `{"role":"summarizer","adapter":"openai_chat","model_id":"chat","endpoint":"https://model.test","modalities":["text","image"],"placement":"primary","limits":`
	for _, bad := range []string{`null`, `[]`, `{"max_retries":1.5}`, `{"max_retries":null}`, `{"pdf_tokens":0}`, `{"summary_tokens":true}`, `{"api_key_env":"HOME"}`} {
		call("POST", "", draft+bad+"}", 400)
		call("POST", "/test", draft+bad+"}", 400)
	}
	call("POST", "", draft+`{"summary_tokens":500,"max_retries":0,"vision_concurrency":1}}`, 201)
	current := func() store.ModelLimits {
		t.Helper()
		var view service.ModelConfigView
		raw := call("GET", "", "", 200)
		if err := json.Unmarshal(raw, &view); err != nil || len(view.Profiles) != 1 ||
			view.ActiveSummarizer == nil || *view.ActiveSummarizer != 1 || !models.SupportsVision(view.Profiles[0]) {
			t.Fatalf("model settings changed: %s %v", raw, err)
		}
		return view.Profiles[0].Limits()
	}
	if got := current(); got.SummaryTokens != 500 || got.MaxRetries != 0 || got.VisionConcurrency != 1 {
		t.Fatal(got)
	}
	for _, bad := range []string{`{}`, `{"config_revision":2}`, `{"limits":{}}`, `{"config_revision":2,"limits":null}`,
		`{"config_revision":2,"limits":{"timeout_seconds":151}}`, `{"config_revision":2,"limits":{"endpoint":"http://other.test"}}`,
		`{"config_revision":2,"limits":{},"role":"embeddings"}`} {
		call("PUT", "/1/limits", bad, 400)
	}
	call("PUT", "/1/limits", `{"config_revision":1,"limits":{}}`, 409)
	call("PUT", "/1/limits", `{"config_revision":2,"limits":{"pdf_tokens":4000,"timeout_seconds":80}}`, 200)
	if got := current(); got.PDFTokens != 4000 || got.TimeoutSeconds != 80 || got.MaxRetries != 4 {
		t.Fatalf("expected replacement with defaults for omitted keys, got %+v", got)
	}
	call("PUT", "/1/limits", `{"config_revision":3,"limits":{}}`, 200)
	if got := current(); got != (store.ModelProfile{}).Limits() {
		t.Fatal(got)
	}
	call("DELETE", "/1", "", 200)
	call("PUT", "/1/limits", `{"config_revision":5,"limits":{}}`, 404)
}

func TestModelDiscoveryAndProbe(t *testing.T) {
	call := modelDashboard(t)
	t.Setenv("CYBERDATA_MODEL_TEST_KEY", "private-value")
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer private-value" {
			t.Error("expected API key")
			http.Error(w, "unauthorized", 401)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/models":
			fmt.Fprint(w, `{"data":[{"id":"encoder"},{"id":" encoder "},{"id":"private-value"}]}`)
		case "POST /v1/embeddings":
			var req struct {
				Model string   `json:"model"`
				Input []string `json:"input"`
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "encoder" || len(req.Input) != 1 || !strings.Contains(req.Input[0], "synthetic") {
				t.Errorf("unexpected embedding probe: %+v", req)
			}
			fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1,0,0]}]}`)
		case "POST /v1/chat/completions":
			var req struct {
				Messages []json.RawMessage `json:"messages"`
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) < 2 || !bytes.Contains(req.Messages[1], []byte("data:image/jpeg;base64,")) {
				t.Error("vision test omitted the synthetic image")
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"private-value"}}]}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()

	base := fmt.Sprintf(`{"role":"embeddings","adapter":"openai_embeddings","endpoint":%q`, provider.URL)
	for _, extra := range []string{`"api_key_env":"HOME"`, `"api_key":"private-value","api_key_env":"CYBERDATA_MODEL_KEY"`, `"api_key":"private-value\n"`, `"api_key_env":"CYBERDATA_MODEL_private-value"`, `"options":{"api_key_env":"HOME"}`} {
		for _, path := range []string{"", "/test", "/discover"} {
			call("POST", path, base+`,"model_id":"encoder",`+extra+"}", 400)
		}
	}
	base += `,"api_key_env":"CYBERDATA_MODEL_TEST_KEY"`
	var list struct {
		IDs []string `json:"model_ids"`
	}
	if err := json.Unmarshal(call("POST", "/discover", base+"}", 200), &list); err != nil || !slices.Equal(list.IDs, []string{"encoder"}) {
		t.Fatalf("discovery: %+v, %v", list, err)
	}
	call("POST", "/test", base+"}", 400)
	draft := base + `,"model_id":"  encoder  ","placement":"primary"}`
	var res models.TestResult
	if err := json.Unmarshal(call("POST", "/test", draft, 200), &res); err != nil || !res.OK || res.Dimensions != 3 {
		t.Fatalf("test draft: %+v, %v", res, err)
	}
	vision := fmt.Sprintf(`{"role":"summarizer","adapter":"openai_chat","endpoint":%q,"model_id":"chat","modalities":["text","image"],"api_key_env":"CYBERDATA_MODEL_TEST_KEY"}`, provider.URL)
	if err := json.Unmarshal(call("POST", "/test", vision, 200), &res); err != nil || !res.OK || res.Role != "summarizer" {
		t.Fatalf("test vision draft: %+v, %v", res, err)
	}
	var cfg struct {
		service.ModelConfigView
		Diagnostics []models.Diagnostic `json:"model_diagnostics"`
	}
	if err := json.Unmarshal(call("GET", "", "", 200), &cfg); err != nil || cfg.ConfigRevision != 1 || len(cfg.Profiles)+len(cfg.Health)+len(cfg.Diagnostics) != 0 {
		t.Fatalf("draft tests changed model settings or health: %+v, %v", cfg, err)
	}
	var p store.ModelProfile
	if err := json.Unmarshal(call("POST", "", draft, 201), &p); err != nil || p.ProfileID != "encoder" || p.Endpoint != provider.URL+"/v1/embeddings" {
		t.Fatalf("saved draft: %+v, %v", p, err)
	}
	call("POST", fmt.Sprintf("/%d/test", p.ProfileRowID), "", 200)
	if err := json.Unmarshal(call("POST", "", vision, 201), &p); err != nil {
		t.Fatal(err)
	}
	call("POST", fmt.Sprintf("/%d/test", p.ProfileRowID), "", 200)
	if err := json.Unmarshal(call("GET", "", "", 200), &cfg); err != nil || len(cfg.Diagnostics) == 0 ||
		cfg.Diagnostics[0].ProfileRowID != p.ProfileRowID || cfg.Diagnostics[0].HTTPStatus != 200 {
		t.Fatalf("saved probe diagnostics: %+v %v", cfg.Diagnostics, err)
	}
}

func TestModelChainRoutes(t *testing.T) {
	call := modelDashboard(t)
	const chat = `{"role":"summarizer","adapter":"openai_chat","endpoint":"http://localhost:8000",`
	const first = chat + `"model_id":"primary","activate":true}`
	const next = chat + `"model_id":"backup","placement":"fallback"}`
	const saved = chat + `"model_id":"spare"}`
	const embed = `{"role":"embeddings","adapter":"nemotron_v2","endpoint":"http://localhost:8000",`
	call("POST", "", next, 400)
	call("POST", "", first+" {}", 400)
	call("POST", "", first, 201)
	call("POST", "", next, 201)
	call("POST", "", saved, 201)
	call("POST", "", embed+`"model_id":"vectors","placement":"primary"}`, 201)
	call("POST", "", embed+`"model_id":"backup","placement":"fallback"}`, 201)
	check := func(primary int, fallbacks ...int) int64 {
		t.Helper()
		var view struct {
			Revision       int64 `json:"config_revision"`
			Chat           int   `json:"active_summarizer_rowid"`
			Embeddings     int   `json:"active_embeddings_rowid"`
			Fallbacks      []int `json:"summarizer_fallbacks"`
			EmbedFallbacks []int `json:"embeddings_fallbacks"`
		}
		raw := call("GET", "", "", 200)
		if err := json.Unmarshal(raw, &view); err != nil || view.Chat != primary || !slices.Equal(view.Fallbacks, fallbacks) ||
			view.Embeddings != 4 || !slices.Equal(view.EmbedFallbacks, []int{5}) {
			t.Fatalf("unexpected model configuration: %s", raw)
		}
		return view.Revision
	}
	rev := check(1, 2)
	for _, bad := range []string{`{}`, `{"role":"summarizer"}`, `{"role":"summarizer","profile_rowids":null}`,
		`{"role":"summarizer","profile_rowids":[1,1]}`, `{"role":"summarizer","profile_rowids":[1,4]}`,
		`{"role":"invalid","profile_rowids":[]}`, `{"role":"summarizer","profile_rowids":[],"unknown":"value"}`} {
		call("PUT", "/chain", bad, 400)
	}
	call("PUT", "/chain", `{"role":"summarizer","profile_rowids":[],"config_revision":1}`, 409)
	call("POST", "", chat+`"model_id":"stale","config_revision":1}`, 409)
	call("DELETE", "/1?config_revision=1", "", 409)
	call("DELETE", "/1?config_revision=bad", "", 400)
	call("DELETE", "/1?config_revision=1&config_revision=2", "", 400)
	call("PUT", "/chain", fmt.Sprintf(`{"role":"summarizer","profile_rowids":[3,2,1],"config_revision":%d}`, rev), 200)
	rev = check(3, 2, 1)
	call("DELETE", fmt.Sprintf("/3?config_revision=%d", rev), "", 200)
	check(2, 1)
	call("POST", "/3/test", "", 404)
	call("DELETE", "/3", "", 404)
	call("PUT", "/chain", `{"role":"summarizer","profile_rowids":[]}`, 200)
	check(0)
	call("POST", "/1/activate", "", 200)
	check(1)
	call("DELETE", "/1", "", 200)
	check(0)
}

func TestSavedAPIKey(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer private-value" {
			t.Error("missing saved bearer token")
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"encoder"},{"id":"private-value"}]}`)
			return
		}
		fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1,0,0]}]}`)
	}))
	defer provider.Close()
	path := filepath.Join(t.TempDir(), "models.db")
	call, st := openModelDashboard(t, path)
	base := fmt.Sprintf(`{"role":"embeddings","adapter":"openai_embeddings","endpoint":%q,"model_id":"encoder",`, provider.URL)
	draft := base + `"api_key":"private-value"}`
	call("POST", "/discover", draft, 200)
	call("POST", "/test", draft, 200)
	var saved struct {
		RowID  int64 `json:"profile_rowid"`
		HasKey bool  `json:"has_api_key"`
	}
	if err := json.Unmarshal(call("POST", "", draft, 201), &saved); err != nil || !saved.HasKey {
		t.Fatal("expected saved API key indicator", err)
	}
	if runtime.GOOS != "windows" {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			info, err := os.Stat(path + suffix)
			if err != nil || info.Mode().Perm()&0077 != 0 {
				t.Fatalf("database file %q must be private: %v", suffix, err)
			}
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	call, _ = openModelDashboard(t, path)
	if !bytes.Contains(call("GET", "", "", 200), []byte(`"has_api_key":true`)) {
		t.Fatal("missing saved key after restart")
	}
	if !bytes.Contains(call("POST", fmt.Sprintf("/%d/test", saved.RowID), "", 200), []byte(`"ok":true`)) {
		t.Fatal("saved model test failed")
	}
	ref := fmt.Sprintf(`"api_key_profile_rowid":%d}`, saved.RowID)
	for _, route := range []string{"/discover", "/test", ""} {
		call("POST", route, strings.Replace(base, provider.URL, "https://other.invalid", 1)+ref, 400)
		call("POST", route, base+`"api_key":"private-value",`+ref, 400)
		want := 200
		if route == "" {
			want = 201
		}
		call("POST", route, base+ref, want)
	}
	call("DELETE", fmt.Sprintf("/%d", saved.RowID), "", 200)
	call("POST", "/test", base+ref, 404)
}

func TestEditExistingModelKey(t *testing.T) {
	t.Setenv("CYBERDATA_MODEL_TOKEN", "private-value")
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer private-value" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1,0,0]}]}`)
	}))
	defer provider.Close()
	call := modelDashboard(t)
	var p store.ModelProfile
	if err := json.Unmarshal(call("POST", "", fmt.Sprintf(`{"role":"embeddings","adapter":"openai_embeddings","endpoint":%q,"model_id":"existing","placement":"primary"}`, provider.URL), 201), &p); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/%d", p.ProfileRowID)
	probe := func(want bool) {
		t.Helper()
		var res models.TestResult
		if err := json.Unmarshal(call("POST", path+"/test", "", 200), &res); err != nil || res.OK != want {
			t.Fatalf("probe: %+v %v", res, err)
		}
	}
	probe(false)
	for _, bad := range []string{`"api_key":""`, `"api_key_env":"HOME"`, `"api_key":"bad key"`, `"api_key":"private-value","clear":true`, `"clear":false`, `"endpoint":"https://other.invalid"`} {
		call("PUT", path+"/credentials", `{"config_revision":2,`+bad+"}", 400)
	}
	call("PUT", path+"/credentials", `{"config_revision":2,"api_key":"private-value"}`, 200)
	call("PUT", path+"/credentials", `{"config_revision":2,"clear":true}`, 409)
	probe(true)
	call("PUT", path+"/credentials", `{"config_revision":3,"api_key_env":"CYBERDATA_MODEL_TOKEN"}`, 200)
	probe(true)
	call("PUT", path+"/credentials", `{"config_revision":4,"clear":true}`, 200)
	probe(false)
}
