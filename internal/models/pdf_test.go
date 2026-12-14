// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package models

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestVisionLocalOnly(t *testing.T) {
	for address, want := range map[string]bool{
		"127.0.0.1:8080": true, "[::1]:80": true, "[::ffff:192.168.0.1]:80": true,
		"10.2.1.1:81": true, "[fd00::1]:8080": true, "203.0.113.5:80": false,
		"169.254.169.254:80": false, "not-an-ip": false,
	} {
		if privateAddress(address) != want {
			t.Error(address)
		}
	}
	client := NewClient()
	data := []byte("fixture-image")
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), "data:image/jpeg;base64,"+base64.StdEncoding.EncodeToString(data)) {
			t.Error("missing image")
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/other", 307)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"document_type\":\"Report\",\"summary\":\"Test summary\"}\n---TRANSCRIPT---\nFixture 42"}}]}`)
	}))
	defer server.Close()
	profile := store.ModelProfile{ProfileRowID: 1, Role: "summarizer", Adapter: "openai_chat", Endpoint: server.URL, Approved: true}
	if _, err := client.AnalyzePDF(t.Context(), profile, data); err == nil {
		t.Fatal("sent to text model")
	}
	profile.Options = map[string]any{"modalities": []string{"image"}}
	if res, err := client.AnalyzePDF(t.Context(), profile, data); err != nil || res.Transcript != "Fixture 42" || res.Insights.DocumentType != "Report" {
		t.Fatalf("analyze %+v %v", res, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := client.AnalyzePDF(ctx, profile, data); err == nil {
		t.Fatal("cancelled page succeeded")
	}
	public := profile
	public.Endpoint = "http://203.0.113.5:8000"
	if _, err := client.AnalyzePDF(t.Context(), public, data); err == nil || !strings.Contains(err.Error(), "private-network") {
		t.Fatal("public page policy", err)
	}
	if h, ok := client.GetHealth(profile.ProfileRowID); !ok || h.Status != "healthy" {
		t.Fatal("cancelled or blocked page affected health", h)
	}
	profile.Endpoint += "/redirect"
	if _, err := client.AnalyzePDF(t.Context(), profile, data); err == nil {
		t.Fatal("followed redirect")
	}
	if calls.Load() != 2 {
		t.Fatal("unexpected number of sends")
	}
}
