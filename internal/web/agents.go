// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package web

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os/exec"
	"time"

	"github.com/RamboRogers/cyberdata/internal/agentsetup"
	"github.com/RamboRogers/cyberdata/internal/version"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (s *Server) registerAgentRoutes(mux *http.ServeMux) {
	// These are static public assets. Neither contains machine-specific data.
	mux.HandleFunc("GET /api/agents/SKILL.md", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(agentsetup.Skill)
	})
	mux.HandleFunc("GET /api/agents/cyberdata-search.zip", func(w http.ResponseWriter, _ *http.Request) {
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		f, err := z.Create("cyberdata-search/SKILL.md")
		if err == nil {
			_, err = f.Write(agentsetup.Skill)
		}
		if z.Close() != nil || err != nil {
			writeErr(w, 500, errors.New("could not package the skill"))
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="cyberdata-search.zip"`)
		_, _ = buf.WriteTo(w)
	})
	mux.Handle("POST /api/agents/{action}", s.requireOperator(http.HandlerFunc(s.agentSetup)))
}

func (s *Server) agentSetup(w http.ResponseWriter, r *http.Request) {
	// A remotely reachable dashboard must never install into the daemon user's home.
	peer, _, _ := net.SplitHostPort(r.RemoteAddr)
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	if !net.ParseIP(peer).IsLoopback() || (host != "localhost" && !net.ParseIP(host).IsLoopback()) {
		writeErr(w, http.StatusForbidden, errors.New("open AI Connect on the CyberData host for local installation"))
		return
	}
	var req struct {
		Client  string `json:"client"`
		Profile string `json:"profile"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
		writeErr(w, http.StatusBadRequest, errors.New("invalid agent setup request"))
		return
	}

	action := r.PathValue("action")
	if action == "test" {
		if !s.testRelay(r.Context()) {
			writeErr(w, http.StatusBadGateway, errors.New("the local MCP relay could not retrieve index status. Check the executable and relay paths"))
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	installer := agentsetup.Installer{StateDir: s.svc.Config.StateDir, Binary: s.svc.BinaryPath, Socket: s.svc.Config.SocketPath}
	status, err := installer.Run(req.Client, req.Profile, action)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "profiles": status.Profiles})
		return
	}
	writeJSON(w, http.StatusOK, status)
}

// Exercise the exact local command shown in AI Connect, including its IPC hop.
// Never launch a command read from a third-party configuration or request.
func (s *Server) testRelay(parent context.Context) bool {
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.svc.BinaryPath, "mcp", "stdio", "--socket", s.svc.Config.SocketPath)
	client := mcp.NewClient(&mcp.Implementation{Name: "cyberdata-dashboard", Version: version.Current}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		return false
	}
	defer session.Close()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "get_index_status", Arguments: map[string]any{}})
	return err == nil && !result.IsError
}
