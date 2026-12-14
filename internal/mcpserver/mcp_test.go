// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/RamboRogers/cyberdata/v2/internal/version"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Capture the request after the SDK validates the wire arguments.
type findBackend struct {
	Backend
	request service.FindInFileRequest
}

func (b *findBackend) FindInFile(_ context.Context, req service.FindInFileRequest) (*service.FindInFileResponse, error) {
	b.request = req
	return &service.FindInFileResponse{FileID: req.FileID, FileRevision: 7}, nil
}

func TestSearchClient(t *testing.T) {
	// Exercise both the initialize handshake and current SDK discovery.
	for name, protocol := range map[string]string{"initialize": "2025-11-25", "discover": ""} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			backend := &findBackend{}
			local, remote := mcp.NewInMemoryTransports()
			server, err := NewServer(backend, nil).Connect(ctx, remote, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			session, err := client.Connect(ctx, local, &mcp.ClientSessionOptions{ProtocolVersion: protocol})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()

			if info := session.InitializeResult().ServerInfo; info == nil || info.Version != version.Current {
				t.Fatalf("expected server version %s, got %+v", version.Current, info)
			}
			instructions := session.InitializeResult().Instructions
			list, err := session.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			// A search client should discover the full workflow and no operator tools.
			want := map[string]bool{"search_files": true, "inspect_file": true, "find_in_file": true, "read_file": true, "get_index_status": true}
			for _, tool := range list.Tools {
				if !want[tool.Name] {
					t.Errorf("unexpected tool %q", tool.Name)
				}
				if tool.Description == "" || !strings.Contains(instructions, tool.Name) {
					t.Errorf("missing search guidance for %s", tool.Name)
				}
				delete(want, tool.Name)
			}
			if len(want) != 0 {
				t.Errorf("missing search tools: %v", want)
			}

			// Older clients omit file_revision. New clients can pin a passage
			// lookup to the revision they inspected.
			args := map[string]any{"file_id": "quote", "query": "deposit"}
			for _, revision := range []int64{0, 7} {
				if revision != 0 {
					args["file_revision"] = revision
				}
				res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "find_in_file", Arguments: args})
				if err != nil {
					t.Fatal(err)
				}
				if res.IsError {
					detail, _ := json.Marshal(res.Content)
					t.Fatalf("find_in_file at revision %d failed: %s", revision, detail)
				}
				got := backend.request
				if got.FileID != "quote" || got.Query != "deposit" || got.FileRevision != revision {
					t.Errorf("find_in_file at revision %d sent %+v", revision, got)
				}
			}
		})
	}
}
