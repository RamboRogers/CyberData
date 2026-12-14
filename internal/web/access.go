// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/RamboRogers/cyberdata/v2/internal/mcpserver"
)

// Access is shared by the loopback and authenticated dashboards. The only
// certificate published here is the public trust anchor, never a signing key.
type Access struct {
	Keys *mcpserver.Keyring
	CA   []byte
}

func (a *Access) Fingerprint() string {
	block, _ := pem.Decode(a.CA)
	if block == nil || block.Type != "CERTIFICATE" {
		return ""
	}
	hash := sha256.Sum256(block.Bytes)
	return strings.ToUpper(hex.EncodeToString(hash[:]))
}

func (s *Server) WithAccess(a *Access) *Server {
	s.access = a
	return s
}

func (s *Server) sharedRoots() []string {
	if s.access == nil || s.access.Keys == nil {
		return nil
	}
	var roots []string
	seen := map[string]bool{}
	for _, key := range s.access.Keys.List() {
		for _, id := range key.AllowedRoots {
			if !seen[id] {
				roots = append(roots, id)
				seen[id] = true
			}
		}
	}
	return roots
}

func (s *Server) registerAccessRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/access", s.accessStatus)
	mux.HandleFunc("GET /api/access/ca.pem", func(w http.ResponseWriter, r *http.Request) {
		if s.access == nil || s.access.Fingerprint() == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-pem-file")
		w.Header().Set("Content-Disposition", `attachment; filename="CyberData-CA.pem"`)
		_, _ = w.Write(s.access.CA)
	})
	for _, path := range []string{"POST /api/access/keys", "PUT /api/access/keys/{id}", "POST /api/access/keys/{id}/rotate", "DELETE /api/access/keys/{id}"} {
		mux.Handle(path, s.requireOperator(http.HandlerFunc(s.changeKey)))
	}
}

func (s *Server) accessStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.svc.Config
	// Expose only explicit display fields. Configuration objects contain secrets.
	info := struct {
		MCPEndpoint   string          `json:"mcp_endpoint"`
		MCPMode       string          `json:"mcp_mode"`
		AdminEndpoint string          `json:"admin_endpoint"`
		AdminMode     string          `json:"admin_mode"`
		Managed       bool            `json:"managed_keys"`
		Keys          []mcpserver.Key `json:"keys"`
		Fingerprint   string          `json:"ca_sha256"`
	}{
		MCPEndpoint:   cfg.HTTPMCP.Endpoint(),
		MCPMode:       cfg.HTTPMCP.TLSMode,
		AdminEndpoint: cfg.RemoteAdmin.Endpoint(),
		AdminMode:     cfg.RemoteAdmin.TLSMode,
		Keys:          []mcpserver.Key{},
	}
	if s.access != nil {
		info.Fingerprint = s.access.Fingerprint()
		if s.access.Keys != nil {
			info.Managed = cfg.HTTPMCP.ManagedKeys
			info.Keys = s.access.Keys.List()
		}
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) changeKey(w http.ResponseWriter, r *http.Request) {
	if s.access == nil || s.access.Keys == nil || !s.svc.Config.HTTPMCP.ManagedKeys {
		writeErr(w, http.StatusForbidden, mcpserver.ErrManagedKeysDisabled)
		return
	}
	id := r.PathValue("id")
	var input struct {
		Name  string   `json:"name"`
		Roots []string `json:"allowed_roots"`
	}
	if r.Method == http.MethodPut || id == "" {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF || id != "" && input.Name != "" {
			writeErr(w, 400, errors.New("invalid key settings"))
			return
		}
		roots, err := s.svc.Store.ListRoots(r.Context(), false)
		if err != nil {
			writeErr(w, 500, errors.New("could not check folder access"))
			return
		}
		enabled := map[string]bool{}
		for _, root := range roots {
			enabled[root.RootID] = root.Enabled
		}
		for _, root := range input.Roots {
			if !enabled[root] {
				writeErr(w, 409, errors.New("a selected folder is no longer available. Refresh the folder list"))
				return
			}
		}
	}
	ring := s.access.Keys
	var err error
	var token string
	result := map[string]any{"ok": true}
	status := http.StatusOK
	switch {
	case r.Method == http.MethodDelete:
		err = ring.Revoke(id)
	case r.Method == http.MethodPut:
		err = ring.Update(id, input.Roots)
	case id != "":
		token, err = ring.Rotate(id)
	default:
		var key mcpserver.Key
		key, token, err = ring.Create(input.Name, input.Roots)
		result["key"] = key
		status = http.StatusCreated
	}
	if err != nil {
		status = 400
		if errors.Is(err, mcpserver.ErrKeyNotFound) {
			status = 404
		}
		if errors.Is(err, mcpserver.ErrKeyStore) {
			status = 500
			err = mcpserver.ErrKeyStore
		}
		writeErr(w, status, err)
		return
	}
	if token != "" {
		result["token"] = token
	}
	writeJSON(w, status, result)
}
