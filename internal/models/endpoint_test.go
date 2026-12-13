// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package models

import "testing"

func TestModelEndpoint(t *testing.T) {
	for _, tc := range []struct{ role, adapter, raw, want string }{
		{"summarizer", "openai_chat", "http://localhost:8000", "http://localhost:8000/v1/chat/completions"},
		{"embeddings", "openai_embeddings", "http://[::1]:8000/v1/", "http://[::1]:8000/v1/embeddings"},
		{"embeddings", "nemotron_v2", "https://model.test/proxy/v1", "https://model.test/proxy/v2/embed"},
		{"summarizer", "openai_chat", "https://model.test/custom/chat", "https://model.test/custom/chat"},
		{"embeddings", "openai_embeddings", "https://model.test/v1/embeddings", "https://model.test/v1/embeddings"},
		{"summarizer", "openai_chat", "https://model.test/v1/embeddings", ""},
		{"embeddings", "nemotron_v2", "https://model.test/v1/chat/completions/", ""},
		{"embeddings", "openai_chat", "https://model.test", ""},
		{"invalid", "openai_chat", "https://model.test", ""},
	} {
		got, err := Endpoint(tc.role, tc.adapter, tc.raw)
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("%+v: got %q, %v", tc, got, err)
		}
	}
	for _, bad := range []string{"localhost:8000", "https://", "file:///tmp/a", "http://user:token@model.test",
		"http://model.test:65536", "http://model.test:0", "http://model.test?key=a", "http://model.test/#secret"} {
		if _, err := Endpoint("summarizer", "openai_chat", bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
