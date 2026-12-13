// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package agentsetup

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestConfigureRoundTrip(t *testing.T) {
	const binary = "/Applications/文件 app/quoted \"path\"/cyberdata"
	const socket = "/tmp/it's a #socket\\name"
	for _, tc := range []struct{ client, original string }{
		{"hermes", ""},
		{"hermes", "# comment\nfoo: 3"},
		{"hermes", "mcp_servers: {}\n"},
		{"hermes", "mcp_servers: { }\n"},
		{"hermes", "mcp_servers: {other: {command: hello}}\n"},
		{"hermes", "mcp_servers:\n    # x\n    other:\n      command: a\nother: '1'\n"},
		{"hermes", "settings: text\r\nmcp_servers:\r\n  another: {}\r\n"},
		{"codex", ""},
		{"codex", `[projects.'C:\Users\me\Project #1']
trust_level = "trusted"
[projects."D:\\Code\\project"]
trust_level = "trusted"
`},
		{"codex", `[[skills.config]]
path="/Users/jane/.agents/skills/x"
enabled = true
[mcp_servers."example"]
command = 'test'
args = [
  "#[a]", # comment
  "foo",
]
[projects."/Users/jane/Project #1"]
trust_level = "trusted"
`},
		{"codex", "# Comments\nmodel = 'abc'\n[mcp_servers.other]\nargs = [\n  \"hello\",\n]\n"},
		{"codex", "[mcp_servers]\n[mcp_servers.other]\ncommand='x'"},
		{"claude-code", "{}"},
		{"claude-code", "{ \n }"},
		{"claude-code", `{"unicode":"🌜","mcpServers":{},"token":"hidden"}`},
		{"claude-desktop", `{"mcpServers":{"other":{"command":"else"}},"mode":true}`},
		{"claude-desktop", "{\n  \"mcpServers\": {\n  }\n}"},
	} {
		t.Run(tc.client, func(t *testing.T) {
			original := []byte(tc.original)
			out, state, err := configure(tc.client, original, binary, socket, false)
			if err != nil || state != "absent" {
				t.Fatalf("install %s %v for %q", state, err, original)
			}
			if tc.client != "codex" {
				var root map[string]any
				group := "mcpServers"
				if tc.client == "hermes" {
					group = "mcp_servers"
					err = yaml.Unmarshal(out, &root)
				} else {
					err = json.Unmarshal(out, &root)
				}
				if err != nil {
					t.Fatalf("invalid output %v: %s", err, out)
				}
				server := root[group].(map[string]any)["cyberdata"].(map[string]any)
				if server["command"] != binary || !slices.Equal(server["args"].([]any), []any{"mcp", "stdio", "--socket", socket}) {
					t.Fatalf("wrong registration: %v", server)
				}
				if tc.client == "hermes" && server["sampling"].(map[string]any)["enabled"] != false {
					t.Fatal("sampling should be disabled")
				}
			}
			again, state, err := configure(tc.client, out, binary, socket, false)
			if err != nil || state != "configured" || !bytes.Equal(again, out) {
				t.Fatalf("repeat %s %v: %s", state, err, out)
			}
			for _, remove := range []bool{true, false} {
				changed, state, err := configure(tc.client, out, "/new/binary", socket, remove)
				if err != nil || state != "existing" || !bytes.Equal(changed, out) {
					t.Fatalf("mismatch %s %v: %s", state, err, changed)
				}
			}
			restored, state, err := configure(tc.client, out, binary, socket, true)
			if err != nil || state != "configured" || !bytes.Equal(restored, original) {
				t.Fatalf("remove %s %v: %q != %q", state, err, restored, original)
			}
		})
	}
}

func TestConfigureKeepsExisting(t *testing.T) {
	for client, cases := range map[string][]string{
		"hermes":         {"mcp_servers:\n  cyberdata:\n    url: https://example.test/mcp", "mcp_servers: { cyberdata: {} }"},
		"codex":          {"[mcp_servers.cyberdata]\nurl='https://example.test'\n", "[mcp_servers.\"cyberdata\"]\ncommand='else'", "mcp_servers = { cyberdata = {} }", "[mcp_servers]\ncyberdata = {}"},
		"claude-code":    {`{"mcpServers":{"cyberdata":{"url":"http://example.test"}}}`},
		"claude-desktop": {`{"mcpServers":{"cyberdata":{}}}`},
	} {
		for _, original := range cases {
			for _, remove := range []bool{false, true} {
				out, state, err := configure(client, []byte(original), "bin", "sock", remove)
				if err != nil || state != "existing" || string(out) != original {
					t.Errorf("%s altered %q: %s %v", client, original, state, err)
				}
			}
		}
	}
}

func TestConfigureRejectsUnsafe(t *testing.T) {
	for client, cases := range map[string][]string{
		"hermes":         {"{{", "[]", "docs: first\n---\ndocs: second", "mcp_servers: []", "mcp_servers: {}\nmcp_servers: {}"},
		"codex":          {"[broken", "bad config", "value='''not closed", "args=[", "value=", "value='unclosed", "mcp_servers = {}", `[mcp_servers."cyber\u0064ata"]`},
		"claude-code":    {`{"mcpServers":[]}`, `{"password":"TOP_SECRET"`, `{"mcpServers":{},"mcpServers":{}}`},
		"claude-desktop": {`# invalid`, `null`},
		"bad":            {""},
	} {
		for _, original := range cases {
			out, _, err := configure(client, []byte(original), "bin", "sock", false)
			if err == nil || strings.Contains(err.Error(), "TOP_SECRET") || string(out) != original {
				t.Errorf("%s accepted %q: %v", client, original, err)
			}
		}
	}
}

func TestConfigureWithClientEdits(t *testing.T) {
	for _, client := range []string{"codex", "hermes", "claude-code", "claude-desktop"} {
		t.Run(client, func(t *testing.T) {
			before := []byte("model = 'abc'") // no trailing newline
			if client != "codex" {
				before = []byte("{}")
			}
			data, _, err := configure(client, before, "bin", "socket", false)
			if err != nil {
				t.Fatal(err)
			}
			var changed, alongside string
			if client == "codex" {
				changed = string(data) + "enabled = false\n"
				alongside = string(data) + "[mcp_servers.other]\ncommand = 'other'\n"
			} else {
				changed = strings.Replace(string(data), `{"command":`, `{"env":{"name":"value"},"command":`, 1)
				alongside = strings.Replace(string(data), `{"cyberdata":`, `{"other":{},"cyberdata":`, 1)
			}
			kept, state, err := configure(client, []byte(changed), "bin", "socket", true)
			if err != nil || state != "existing" || string(kept) != changed {
				t.Fatalf("edited entry: %s %v: %q", state, err, kept)
			}
			clean, state, err := configure(client, []byte(alongside), "bin", "socket", true)
			if err != nil || state != "configured" || bytes.Contains(clean, []byte("cyberdata")) || !bytes.Contains(clean, []byte("other")) {
				t.Fatalf("sibling entry: %s %v: %q", state, err, clean)
			}
			if client == "codex" && !strings.Contains(string(clean), "'abc'\n[mcp_servers.other]") {
				t.Fatalf("merged TOML lines: %q", clean)
			}
		})
	}
}
