// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package agentsetup

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

var errConfig = errors.New("cannot safely edit this client configuration. Use the manual MCP setup")

// configure plans one insertion or deletion. Never reserialize a client's
// settings, which may include comments, secrets, or unrecognized extensions.
func configure(client string, data []byte, binary, socket string, remove bool) ([]byte, string, error) {
	if !utf8.ValidString(binary) || !utf8.ValidString(socket) || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return data, "", errConfig
	}
	command, _ := json.Marshal(binary)
	args, _ := json.Marshal([]string{"mcp", "stdio", "--socket", socket})
	if client == "codex" {
		return codexConfig(data, "\n[mcp_servers.cyberdata]\ncommand = "+string(command)+"\nargs = "+string(args)+"\n", remove)
	}
	// JSON objects also work as YAML flow mappings.
	payload := `{"command":` + string(command) + `,"args":` + string(args)
	key := "mcpServers"
	switch client {
	case "hermes":
		key = "mcp_servers"
		payload += `,"sampling":{"enabled":false}`
	case "claude-code", "claude-desktop":
	default:
		return data, "", errConfig
	}
	payload += "}"

	src := data
	if client != "hermes" {
		if len(bytes.TrimSpace(src)) == 0 {
			src = []byte("{}\n")
		}
		if !json.Valid(src) {
			return data, "", errConfig
		}
	}
	root, err := configRoot(src)
	if err != nil {
		return data, "", err
	}
	group, servers, err := mappingField(root, key)
	if err != nil {
		return data, "", err
	}
	// Keep the generated wrapper distinguishable from an existing empty map.
	outer := key + `: {"cyberdata":` + payload + "}"
	if root.Style&yaml.FlowStyle != 0 {
		outer = `"` + key + `": {"cyberdata":` + payload + "}"
	}
	parent, entry := root, outer
	if servers != nil {
		node, _, err := mappingField(servers, "cyberdata")
		if err != nil {
			return data, "", err
		}
		inner := "cyberdata: " + payload
		if servers.Style&yaml.FlowStyle != 0 {
			inner = `"cyberdata": ` + payload
		}
		if node != nil {
			// Only remove an intact generated entry. If someone added other
			// servers to our wrapper, leave the containing mapping in place.
			var out []byte
			var ok bool
			if len(servers.Content) == 2 {
				out, ok = dropField(src, root, group, outer)
			}
			if !ok {
				out, ok = dropField(src, servers, node, inner)
			}
			if !ok {
				out, ok = dropField(src, servers, node, `"cyberdata":`+payload)
			}
			if !ok {
				return data, "existing", nil
			}
			if remove {
				if _, err := configRoot(out); err != nil || (client != "hermes" && !json.Valid(out)) {
					return data, "", errConfig
				}
				return out, "configured", nil
			}
			return data, "configured", nil
		}
		parent, entry = servers, inner
	}
	if remove {
		return data, "absent", nil
	}
	pos := yamlOffset(src, parent)
	if parent.Style&yaml.FlowStyle != 0 {
		if pos >= len(src) || src[pos] != '{' {
			return data, "", errConfig
		}
		pos++
		if len(parent.Content) > 0 {
			entry += ","
		}
	} else {
		start := bytes.LastIndexByte(src[:pos], '\n') + 1
		indent := src[start:pos]
		if len(bytes.TrimSpace(indent)) != 0 {
			return data, "", errConfig
		}
		entry += "\n" + string(indent)
	}
	out := spliceConfig(src, pos, pos, entry)
	if _, err := configRoot(out); err != nil || (client != "hermes" && !json.Valid(out)) {
		return data, "", errConfig
	}
	return out, "absent", nil
}

func configRoot(data []byte) (*yaml.Node, error) {
	// Require the same line breaks that yamlOffset counts.
	if bytes.ContainsAny(data, "\u0085\u2028\u2029") || bytes.Count(data, []byte("\r")) != bytes.Count(data, []byte("\r\n")) {
		return nil, errConfig
	}
	d := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := d.Decode(&doc); err == io.EOF {
		return &yaml.Node{Kind: yaml.MappingNode, Line: 1, Column: 1}, nil
	} else if err != nil || len(doc.Content) != 1 || d.Decode(new(yaml.Node)) != io.EOF {
		return nil, errConfig
	}
	return doc.Content[0], nil
}

func mappingField(m *yaml.Node, key string) (*yaml.Node, *yaml.Node, error) {
	if m.Kind != yaml.MappingNode || m.Anchor != "" || m.Style&yaml.TaggedStyle != 0 {
		return nil, nil, errConfig
	}
	var field, value *yaml.Node
	seen := map[string]bool{}
	for i := 0; i < len(m.Content); i += 2 {
		k := m.Content[i]
		if k.Kind != yaml.ScalarNode || k.Tag == "!!merge" || seen[k.Value] {
			return nil, nil, errConfig
		}
		seen[k.Value] = true
		if k.Value == key {
			field, value = k, m.Content[i+1]
		}
	}
	return field, value, nil
}

// yaml.v3 reports 1-based rune positions, including in single-line JSON.
func yamlOffset(data []byte, n *yaml.Node) int {
	i := 0
	for line := 1; line < n.Line; line++ {
		i += bytes.IndexByte(data[i:], '\n') + 1
	}
	for c := 1; c < n.Column && i < len(data); c++ {
		_, size := utf8.DecodeRune(data[i:])
		i += size
	}
	return i
}

func dropField(src []byte, parent, field *yaml.Node, entry string) ([]byte, bool) {
	start := yamlOffset(src, field)
	if !bytes.HasPrefix(src[start:], []byte(entry)) {
		return nil, false
	}
	end := start + len(entry)
	if parent.Style&yaml.FlowStyle != 0 {
		rest := bytes.TrimLeft(src[end:], " \t\r\n")
		switch {
		case len(rest) > 0 && rest[0] == ',':
			end = len(src) - len(rest) + 1
		case len(rest) > 0 && rest[0] == '}':
			if len(parent.Content) > 2 {
				if start == 0 || src[start-1] != ',' {
					return nil, false
				}
				start--
			}
		default:
			return nil, false
		}
	} else {
		line := bytes.LastIndexByte(src[:start], '\n') + 1
		if len(bytes.TrimSpace(src[line:start])) != 0 || end >= len(src) || src[end] != '\n' {
			return nil, false
		}
		start, end = line, end+1
	}
	return spliceConfig(src, start, end, ""), true
}

func spliceConfig(src []byte, start, end int, replacement string) []byte {
	out := make([]byte, 0, len(src)-(end-start)+len(replacement))
	out = append(out, src[:start]...)
	out = append(out, replacement...)
	return append(out, src[end:]...)
}

var tomlKey = strings.NewReplacer(" ", "", "\t", "", `"`, "", "'", "")

// Codex uses TOML. Only append an independent table. Refuse unsupported
// syntax instead of round-tripping arbitrary TOML without a parser.
func codexConfig(data []byte, block string, remove bool) ([]byte, string, error) {
	text := string(data)
	before, after, match := strings.Cut(text, block)
	if match {
		for line := range strings.Lines(after) {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "[") {
				break
			}
			if line != "" && !strings.HasPrefix(line, "#") {
				return data, "existing", nil // user added more fields
			}
		}
		if len(before) > 0 && len(after) > 0 && !strings.HasSuffix(before, "\n") && !strings.HasPrefix(after, "\n") {
			before += "\n"
		}
	}
	depth := 0
	for raw := range strings.Lines(before + after) {
		// Ignore delimiters in quoted paths, array items, and comments.
		var quote rune
		escaped, continued := false, depth != 0
		line := raw
	loop:
		for i, c := range raw {
			switch {
			case escaped:
				escaped = false
			case quote != 0:
				if c == quote {
					quote = 0
				} else if quote == '"' && c == '\\' {
					escaped = true
				}
			case c == '#':
				line = raw[:i]
				break loop
			case c == '"' || c == '\'':
				quote = c
			case c == '[' || c == '{':
				depth++
			case c == ']' || c == '}':
				depth--
			}
		}
		line = strings.TrimSpace(line)
		if depth < 0 || quote != 0 || strings.Contains(line, `"""`) || strings.Contains(line, "'''") {
			return data, "", errConfig
		}
		if line == "" || continued {
			continue
		}
		header := strings.HasPrefix(line, "[")
		key, val, assignment := strings.Cut(line, "=")
		if header {
			if !strings.HasSuffix(line, "]") || depth != 0 {
				return data, "", errConfig
			}
			key = strings.Trim(line, "[]")
		} else if !assignment || strings.TrimSpace(val) == "" {
			return data, "", errConfig
		}
		key = tomlKey.Replace(key)
		// Codex writes trusted Windows project paths as quoted table keys.
		// A literal projects. prefix cannot configure an MCP server. Keep
		// rejecting escapes that could disguise a server's name elsewhere.
		if header && strings.HasPrefix(key, "projects.") {
			continue
		}
		if strings.Contains(key, "\\") {
			return data, "", errConfig
		}
		if key == "mcp_servers" && (!header || strings.HasPrefix(line, "[[")) {
			if strings.Contains(val, "cyberdata") {
				return data, "existing", nil
			}
			return data, "", errConfig // inline tables can't be extended
		}
		if key == "mcp_servers.cyberdata" || strings.HasPrefix(key, "mcp_servers.cyberdata.") ||
			key == "cyberdata" || strings.HasPrefix(key, "cyberdata.") {
			return data, "existing", nil
		}
	}
	if depth != 0 {
		return data, "", errConfig
	}
	if match {
		if remove {
			return []byte(before + after), "configured", nil
		}
		return data, "configured", nil
	}
	if !remove {
		return []byte(text + block), "absent", nil
	}
	return data, "absent", nil
}
