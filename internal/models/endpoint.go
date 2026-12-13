// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package models

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Endpoint validates an adapter and expands a host or version base to its
// inference URL. Provider-specific full endpoints stay intact.
func Endpoint(role, adapter, raw string) (string, error) {
	var route string
	switch {
	case role == "summarizer" && adapter == "openai_chat":
		route = "/v1/chat/completions"
	case role == "embeddings" && adapter == "openai_embeddings":
		route = "/v1/embeddings"
	case role == "embeddings" && adapter == "nemotron_v2":
		route = "/v2/embed"
	default:
		return "", errors.New("choose an adapter that matches the model role")
	}
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || strings.ContainsAny(raw, "?#") || strings.HasSuffix(u.Host, ":") {
		return "", errors.New("enter an HTTP or HTTPS server URL without credentials, queries or fragments")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return "", errors.New("enter a server port between 1 and 65535")
		}
	}
	path := strings.TrimRight(u.Path, "/")
	switch {
	case path == "":
		u.Path = route
	case strings.HasSuffix(path, "/v1"), strings.HasSuffix(path, "/v2"):
		u.Path = path[:strings.LastIndexByte(path, '/')] + route
	default:
		for _, known := range []string{"/v1/chat/completions", "/v1/embeddings", "/v2/embed", "/v1/models", "/v1/responses", "/v1/completions"} {
			if known != route && strings.HasSuffix(path, known) {
				return "", fmt.Errorf("use the server base URL or the %s endpoint for this adapter", route)
			}
		}
	}
	return u.String(), nil
}
