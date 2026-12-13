// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package agentsetup

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"unicode/utf8"
)

//go:embed cyberdata-search/SKILL.md
var embeddedSkill []byte

// Keep the installed skill and its receipt hash stable across CRLF checkouts.
var Skill = bytes.ReplaceAll(embeddedSkill, []byte("\r\n"), []byte("\n"))

// Version tracks the installed CyberData Search skill independently of the app.
const Version = "1.0.0"

const (
	begin = "<!-- cyberdata-search:start -->"
	end   = "<!-- cyberdata-search:end -->"
	Rule  = "For saved local documents, load the cyberdata-search skill with skill_view and use CyberData’s search_files first. Wait for results before considering other sources. Honor explicit source choices and local-only requests. For content questions, use inspect_file, find_in_file as needed, and read_file to verify details. Cite the file and source location, and explain any gaps in coverage."
)

type Installer struct {
	StateDir, Binary, Socket string
}

type Status struct {
	Version          string   `json:"version"`
	InstalledVersion string   `json:"installed_version,omitempty"`
	Profile          string   `json:"profile,omitempty"`
	Profiles         []string `json:"profiles,omitempty"`
	ConfigPath       string   `json:"config_path"`
	SkillPath        string   `json:"skill_path,omitempty"`
	SoulPath         string   `json:"soul_path,omitempty"`
	Rule             string   `json:"rule,omitempty"`
	MCP              string   `json:"mcp"`
	Managed          bool     `json:"managed"`
	ManagedMCP       bool     `json:"managed_mcp"`
	NeedsInstall     bool     `json:"needs_install"`
}

// Store ownership and hashes outside the agent's directories. Never store
// credentials, copies of client settings, or user-authored SOUL content.
type receipt struct {
	Version, SkillHash, RuleHash string
	Binary, Socket               string
	NewSoul, NewSkillDir         bool
	NewConfigHash                string
}

func hash(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// Serialize status with changes so another dashboard cannot see a partial install.
var mu sync.Mutex

func (i Installer) Run(client, profile, action string) (Status, error) {
	mu.Lock()
	defer mu.Unlock()
	if action != "status" && action != "install" && action != "remove" {
		return Status{}, errors.New("unknown installation action")
	}
	s := Status{Version: Version}
	t, err := resolve(client, profile, &s)
	if err != nil {
		return s, err
	}
	defer t.Close()
	state, err := os.OpenRoot(i.StateDir)
	if err != nil {
		return s, errors.New("cannot open the CyberData state folder")
	}
	defer state.Close()
	key := hash([]byte(client + "\x00" + filepath.Join(t.Name(), t.config)))
	record := filepath.Join("agent-installs", key+".json")
	if err := i.apply(t, state, record, client, action, &s); err != nil {
		return s, err
	}
	if action != "status" {
		err = i.apply(t, state, record, client, "status", &s)
	}
	return s, err
}

func (i Installer) apply(t target, state *os.Root, record, client, action string, s *Status) error {
	meta, err := readFile(state, record)
	if err != nil {
		return err
	}
	var r receipt
	if meta.data != nil && json.Unmarshal(meta.data, &r) != nil {
		return errors.New("cannot verify the previous CyberData installation")
	}
	s.Managed, s.InstalledVersion = meta.data != nil, r.Version
	remove := action == "remove"
	var edits changes

	// Preflight every destination before touching any file.
	if t.skill != "" {
		f, err := readFile(t.Root, t.skill)
		if err != nil {
			return err
		}
		switch {
		case f.data != nil && hash(f.data) != r.SkillHash:
			if !bytes.Equal(f.data, Skill) {
				return errors.New("SKILL.md contains local changes. Move it aside or restore the installed copy to continue")
			}
			s.InstalledVersion = Version
		case remove:
			edits.add(f, nil)
		default:
			if _, err := t.Lstat(filepath.Dir(t.skill)); errors.Is(err, os.ErrNotExist) {
				r.NewSkillDir = true
			}
			edits.add(f, Skill)
			r.SkillHash = hash(Skill)
		}
	}
	if t.soul != "" {
		s.Rule = Rule
		f, err := readFile(t.Root, t.soul)
		if err != nil {
			return err
		}
		next, err := r.soul(f.data, remove)
		if err != nil {
			return err
		}
		edits.add(f, next)
	}
	config, err := readFile(t.Root, t.config)
	if err != nil {
		return err
	}
	original := config.data
	migrate := false
	// Only remove or migrate the exact registration made by this installer.
	if r.Binary != "" && (remove || i.Binary != r.Binary || i.Socket != r.Socket) {
		clean, match, err := configure(client, original, r.Binary, r.Socket, true)
		if err != nil {
			return err
		}
		if match == "configured" {
			migrate = !remove
			original = clean
			if hash(config.data) == r.NewConfigHash {
				original = nil
			}
		}
		r.Binary, r.Socket, r.NewConfigHash = "", "", ""
	}
	next, mcp, err := configure(client, original, i.Binary, i.Socket, false)
	if err != nil {
		return err
	}
	s.MCP, s.ManagedMCP = mcp, migrate || (r.Binary != "" && mcp == "configured")
	if migrate {
		s.MCP = "update"
	}
	if remove {
		edits.add(config, original)
		edits.add(meta, nil)
	} else {
		if mcp == "absent" {
			edits.add(config, next)
			r.Binary, r.Socket = i.Binary, i.Socket
			r.NewConfigHash = ""
			if original == nil {
				r.NewConfigHash = hash(next)
			}
		}
		if len(edits) != 0 {
			r.Version = Version
			data, err := json.Marshal(r)
			if err != nil {
				return err
			}
			edits.add(meta, data)
		}
	}
	s.NeedsInstall = len(edits) != 0
	if action == "status" {
		return nil
	}
	if err := edits.commit(); err != nil {
		return err
	}
	if remove && r.NewSkillDir && t.skill != "" {
		_ = t.Remove(filepath.Dir(t.skill)) // only if still empty
	}
	return nil
}

func (r *receipt) soul(data []byte, remove bool) ([]byte, error) {
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New("SOUL.md must be a UTF-8 text file")
	}
	start, finish := []byte(begin), []byte(end)
	block := []byte(begin + "\n" + Rule + "\n" + end)
	if bytes.Contains(data, start) || bytes.Contains(data, finish) {
		a, b := bytes.Index(data, start), bytes.Index(data, finish)
		if a < 0 || b < a || bytes.Count(data, start) != 1 || bytes.Count(data, finish) != 1 {
			return nil, errors.New("check the CyberData markers in SOUL.md before continuing")
		}
		b += len(finish)
		if hash(data[a:b]) != r.RuleHash {
			if bytes.Equal(data[a:b], block) {
				return data, nil // matching pre-existing rule belongs to the user
			}
			return nil, errors.New("the CyberData rule in SOUL.md was edited. Restore the original block or move your edits outside the markers")
		}
		if remove {
			if a >= 2 && string(data[a-2:a]) == "\n\n" {
				a -= 2
			}
			if b < len(data) && data[b] == '\n' {
				b++
			}
			block = nil
		}
		out := bytes.Join([][]byte{data[:a], block, data[b:]}, nil)
		if remove && len(out) == 0 && r.NewSoul {
			return nil, nil
		}
		r.RuleHash = hash(block)
		return out, nil
	}
	if remove {
		return data, nil
	}
	r.NewSoul, r.RuleHash = data == nil, hash(block)
	var out bytes.Buffer
	if len(data) > 0 {
		out.Write(data)
		out.WriteString("\n\n")
	}
	out.Write(block)
	out.WriteByte('\n')
	return out.Bytes(), nil
}
