// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package mcpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/indexer"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestHTTPConfig(t *testing.T) {
	key := strings.Repeat("a", 64)
	t.Setenv("TEST_SEARCH", key)
	t.Setenv("TEST_EMPTY", "")
	cfg := config.Defaults()
	svc := &service.Service{Config: cfg}
	h, err := NewHTTPHandler(svc)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/mcp", nil))
	if rec.Code != 404 {
		t.Fatal("HTTP MCP enabled by default")
	}

	for name, c := range map[string]config.HTTPMCPConfig{
		"no key":          {AllowedRoots: []string{"docs"}},
		"missing env":     {AuthTokenEnv: "TEST_EMPTY", AllowedRoots: []string{"docs"}},
		"ambiguous":       {AuthToken: key, AuthTokenEnv: "TEST_SEARCH", AllowedRoots: []string{"docs"}},
		"weak":            {AuthToken: "short", AllowedRoots: []string{"docs"}},
		"malformed":       {AuthToken: key + " bad", AllowedRoots: []string{"docs"}},
		"no roots":        {AuthToken: key},
		"blank root":      {AuthToken: key, AllowedRoots: []string{" "}},
		"same operator":   {AuthToken: key, AllowedRoots: []string{"docs"}, OperatorTokenEnv: "TEST_SEARCH"},
		"bad operator":    {AuthToken: key, AllowedRoots: []string{"docs"}, OperatorTokenEnv: "TEST_EMPTY"},
		"no client scope": {Clients: []config.HTTPMCPClient{{AuthTokenEnv: "TEST_SEARCH"}}},
		"duplicate client": {AuthToken: key, AllowedRoots: []string{"docs"},
			Clients: []config.HTTPMCPClient{{AuthTokenEnv: "TEST_SEARCH", AllowedRoots: []string{"private"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			c.Enabled = true
			cfg.HTTPMCP = c
			if _, err := NewHTTPHandler(svc); err == nil || strings.Contains(err.Error(), key) {
				t.Error("invalid configuration accepted or key included in error")
			}
		})
	}
}

func TestHTTPBoundary(t *testing.T) {
	key := strings.Repeat("a", 64)
	bearer := "Bearer " + key
	cfg := config.Defaults()
	cfg.HTTPMCP = config.HTTPMCPConfig{Enabled: true, AuthToken: key, AllowedRoots: []string{"docs"}}
	h, err := NewHTTPHandler(&service.Service{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		method, path string
		auth, origin []string
		want         int
	}{
		{"POST", "/mcp", nil, nil, 401},
		{"POST", "/mcp", []string{key}, nil, 401},
		{"POST", "/mcp", []string{"Basic " + key}, nil, 401},
		{"POST", "/mcp", []string{bearer, bearer}, nil, 401},
		{"POST", "/mcp", []string{bearer + "x"}, nil, 401},
		{"POST", "/mcp", []string{bearer}, []string{"https://example.test"}, 403},
		{"GET", "/mcp", nil, []string{"null"}, 403},
		{"POST", "/mcp", []string{bearer}, []string{""}, 403},
		{"GET", "/mcp", nil, nil, 401},
		{"DELETE", "/mcp", nil, nil, 401},
		{"GET", "/mcp", []string{bearer}, nil, 405},
		{"POST", "/mcp?access_token=" + key, nil, nil, 400},
		{"GET", "/", []string{bearer}, nil, 404},
		{"GET", "/api/session", []string{bearer}, nil, 404},
		{"GET", "/healthz", []string{bearer}, nil, 404},
		{"POST", "/mcp/", []string{bearer}, nil, 404},
		{"POST", "/mcp", []string{bearer}, nil, 413},
	} {
		var body string
		if tt.want == 413 {
			body = strings.Repeat("x", (1<<20)+1)
		}
		req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header["Authorization"] = tt.auth
		req.Header["Origin"] = tt.origin
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tt.want || strings.Contains(rec.Body.String(), key) || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s got %d, want %d without disclosing credentials or caching", tt.method, req.URL.Path, rec.Code, tt.want)
		}
		if rec.Code == 401 && !strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Bearer ") {
			t.Error("missing bearer challenge")
		}
	}
}

type bearerTransport struct {
	http.RoundTripper
	key string
}

func (tr bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+tr.key)
	return tr.RoundTripper.RoundTrip(r)
}

func TestHTTPClientScopes(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, id := range []string{"home", "work"} {
		if _, err := db.AddRoot(ctx, id, t.TempDir(), id, "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	home, work, operator := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	t.Setenv("TEST_HOME", home)
	t.Setenv("TEST_WORK", work)
	t.Setenv("TEST_OPERATOR", operator)
	cfg, mc := config.Defaults(), models.NewClient()
	cfg.HTTPMCP = config.HTTPMCPConfig{
		Enabled: true, AuthTokenEnv: "TEST_HOME", AllowedRoots: []string{"home"},
		OperatorTokenEnv: "TEST_OPERATOR",
		Clients:          []config.HTTPMCPClient{{AuthTokenEnv: "TEST_WORK", AllowedRoots: []string{"work"}}},
	}
	h, err := NewHTTPHandler(service.New(db, mc, indexer.NewEngine(db, mc, cfg, nil), cfg))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(h)
	defer server.Close()
	for _, tt := range []struct {
		name, protocol, key, root string
		operator                  bool
	}{
		{"initialize", "2025-11-25", home, "home", false},
		{"discover", "", work, "work", false},
		{"operator", "", operator, "home", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			httpClient := &http.Client{Transport: bearerTransport{server.Client().Transport, tt.key}}
			session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
				Endpoint: server.URL + "/mcp", HTTPClient: httpClient,
			}, &mcp.ClientSessionOptions{ProtocolVersion: tt.protocol})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			list, err := session.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := 5
			if tt.operator {
				want += 3
			}
			if len(list.Tools) != want {
				t.Errorf("got %d tools, want %d", len(list.Tools), want)
			}
			res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "get_index_status", Arguments: map[string]any{}})
			if err != nil || res.IsError {
				t.Fatalf("status failed: %v, %v", res, err)
			}
			raw, err := json.Marshal(res.StructuredContent)
			var status service.IndexStatus
			if err != nil || json.Unmarshal(raw, &status) != nil || len(status.Roots) != 1 || status.Roots[0].RootID != tt.root {
				t.Errorf("expected only %s, got %s", tt.root, raw)
			}
		})
	}
}
