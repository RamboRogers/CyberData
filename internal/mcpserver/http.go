// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package mcpserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"

	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Keys use the Bearer token alphabet. Generate at least 32 random bytes and
// encode as hex or base64. Length alone cannot guarantee entropy.
var bearerKey = regexp.MustCompile(`^[a-zA-Z0-9._~+/-]{32,}={0,2}$`)

type httpAccess struct {
	key     Key
	digest  [sha256.Size]byte
	handler http.Handler
}

func NewHTTPHandler(svc *service.Service) (http.Handler, error) {
	if !svc.Config.HTTPMCP.Enabled {
		return http.NotFoundHandler(), nil
	}
	ring, err := NewKeyring(svc, "")
	if err != nil {
		return nil, err
	}
	return ring, nil
}

// Each credential gets a separate immutable tool set and root scope.
func (ring *Keyring) access(key Key, digest [sha256.Size]byte) httpAccess {
	var operator *service.Service
	if key.Operator {
		operator = ring.svc
	}
	server := NewServer(&DirectBackend{Svc: ring.svc, AllowedRoots: key.AllowedRoots}, operator)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return server
	}, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		JSONResponse:                 true,
		MaxRequestBodyBytes:          1 << 20,
		PropagateRequestCancellation: true,
	})
	return httpAccess{key, digest, handler}
}

// Resolve configuration secrets once at startup. Only the key's role and
// ordinal are shown in the dashboard, never environment variable names.
func (ring *Keyring) configuredKeys() error {
	cfg := ring.svc.Config.HTTPMCP
	add := func(field, name, token, env string, roots []string, operator bool) error {
		id := field
		if env != "" {
			if token != "" {
				return fmt.Errorf("set only one of %s or %s_env", field, field)
			}
			token = os.Getenv(env)
			field += "_env"
			if token == "" {
				return fmt.Errorf("%s references an unset or empty environment variable", field)
			}
		}
		if len(token) > 1024 || !bearerKey.MatchString(token) {
			return fmt.Errorf("%s must provide a bearer key of 32 to 1024 characters", field)
		}
		if err := ring.add(Key{ID: id, Name: name, AllowedRoots: roots, Operator: operator}, sha256.Sum256([]byte(token))); err != nil {
			return fmt.Errorf("%s: %w", field, err)
		}
		return nil
	}

	hasSearch := cfg.AuthToken != "" || cfg.AuthTokenEnv != ""
	hasOperator := cfg.OperatorToken != "" || cfg.OperatorTokenEnv != ""
	if !hasSearch && !hasOperator && len(cfg.AllowedRoots) > 0 {
		return fmt.Errorf("allowed_roots requires a corresponding key. Set auth_token_env or configure each client separately")
	}
	if hasSearch {
		if err := add("auth_token", "YAML search", cfg.AuthToken, cfg.AuthTokenEnv, cfg.AllowedRoots, false); err != nil {
			return err
		}
	}
	for i, c := range cfg.Clients {
		if err := add(fmt.Sprintf("clients[%d].auth_token", i), fmt.Sprintf("YAML client %d", i+1), "", c.AuthTokenEnv, c.AllowedRoots, false); err != nil {
			return err
		}
	}
	if hasOperator {
		if err := add("operator_token", "YAML operator", cfg.OperatorToken, cfg.OperatorTokenEnv, cfg.AllowedRoots, true); err != nil {
			return err
		}
	}
	return nil
}

func (ring *Keyring) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.URL.EscapedPath() != "/mcp" {
		http.NotFound(w, r)
		return
	}
	// This endpoint accepts native clients only. Never trust a browser
	// origin based on Host or forwarded headers supplied by the caller.
	if len(r.Header.Values("Origin")) != 0 {
		http.Error(w, "browser origins are not allowed", http.StatusForbidden)
		return
	}
	if r.URL.RawQuery != "" {
		http.Error(w, "query parameters are not supported", http.StatusBadRequest)
		return
	}
	handler := ring.authenticate(r.Header.Values("Authorization"))
	if handler == nil {
		w.Header().Set("WWW-Authenticate", `Bearer realm="CyberData"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.Header.Del("Authorization")
	r.Header.Del("Cookie")
	handler.ServeHTTP(w, r)
}

func (ring *Keyring) authenticate(values []string) http.Handler {
	if len(values) != 1 {
		return nil
	}
	scheme, key, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || len(key) > 1024 || !bearerKey.MatchString(key) {
		return nil
	}
	digest := sha256.Sum256([]byte(key))
	// Release the read lock before the MCP operation. Rotation or revocation
	// blocks all subsequent requests, without waiting for a long file read.
	ring.mu.RLock()
	defer ring.mu.RUnlock()
	var handler http.Handler
	for _, entry := range ring.entries {
		if subtle.ConstantTimeCompare(digest[:], entry.digest[:]) == 1 {
			handler = entry.handler
		}
	}
	return handler
}
