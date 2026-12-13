// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package agentsetup

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
)

type target struct {
	*os.Root
	config, skill, soul string
}

var profileID = regexp.MustCompile("^[a-z0-9][a-z0-9_-]{0,63}$")

func profiles(root *os.Root, base string) []string {
	names := []string{"default"}
	dir := filepath.Join(base, "profiles")
	if info, err := root.Lstat(dir); err != nil || !info.IsDir() {
		return names
	}
	entries, err := root.Open(dir)
	if err != nil {
		return names
	}
	defer entries.Close()
	list, _ := entries.ReadDir(-1)
	for _, entry := range list {
		name := entry.Name()
		if !entry.IsDir() || name == "default" || !profileID.MatchString(name) {
			continue
		}
		// Hermes can leave cache-only directories behind after profile deletion.
		for _, marker := range []string{"config.yaml", "SOUL.md", "profile.yaml", "state.db", "auth.json", ".env"} {
			if info, err := root.Lstat(filepath.Join(dir, name, marker)); err == nil && info.Mode().IsRegular() {
				names = append(names, name)
				break
			}
		}
	}
	slices.Sort(names[1:])
	return names
}

func resolve(client, profile string, status *Status) (target, error) {
	var t target
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return t, errors.New("cannot determine the local user home")
	}
	base := home
	// Only process configuration may choose another home. The browser supplies
	// a client identifier and (for Hermes) an existing profile name, never a path.
	env := map[string]string{"hermes": "HERMES_HOME", "codex": "CODEX_HOME", "claude-code": "CLAUDE_CONFIG_DIR"}[client]
	override := os.Getenv(env)
	if client == "claude-desktop" {
		if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
			return t, errors.New("use the skill ZIP and manual MCP setup for Claude Desktop on this platform")
		}
		// Library/Application Support on macOS and %APPDATA% on Windows.
		override, err = os.UserConfigDir()
		if err != nil || override == "" {
			return t, errors.New("cannot determine the Claude Desktop configuration directory")
		}
	}
	if override != "" && !filepath.IsAbs(override) {
		return t, errors.New("use an absolute client home")
	}
	dir := map[string]string{"hermes": ".hermes", "codex": ".codex", "claude-code": ".claude"}[client]
	if override != "" {
		rel, err := filepath.Rel(home, override)
		if err == nil && filepath.IsLocal(rel) {
			dir = rel
		} else {
			base, dir = override, "."
		}
	}
	t.Root, err = os.OpenRoot(base)
	if err != nil {
		return t, errors.New("cannot open the local client home")
	}
	if client != "hermes" && profile != "" {
		t.Close()
		return t, errors.New("only Hermes supports profile selection")
	}
	switch client {
	case "hermes":
		status.Profiles = profiles(t.Root, dir)
		if profile == "" {
			profile = "default"
		}
		if !slices.Contains(status.Profiles, profile) {
			t.Close()
			return t, errors.New("choose an existing Hermes profile")
		}
		status.Profile = profile
		if profile != "default" {
			dir = filepath.Join(dir, "profiles", profile)
		}
		t.config = filepath.Join(dir, "config.yaml")
		t.soul = filepath.Join(dir, "SOUL.md")
	case "codex":
		t.config = filepath.Join(dir, "config.toml")
		// Codex discovers user skills under HOME even with a custom CODEX_HOME.
		if base != home {
			t.Close()
			return t, errors.New("CODEX_HOME is outside your home folder. Use manual setup")
		}
		dir = ".agents"
	case "claude-code":
		t.config = ".claude.json"
		if override != "" {
			t.config = filepath.Join(dir, ".claude.json")
		}
	case "claude-desktop":
		t.config = filepath.Join(dir, "Claude", "claude_desktop_config.json")
	default:
		t.Close()
		return t, errors.New("unknown client")
	}
	if client != "claude-desktop" {
		t.skill = filepath.Join(dir, "skills", "cyberdata-search", "SKILL.md")
	}
	display := func(path string) string {
		if path == "" {
			return ""
		}
		if base == home && runtime.GOOS != "windows" {
			return filepath.Join("~", path)
		}
		return filepath.Join(base, path)
	}
	status.ConfigPath, status.SkillPath, status.SoulPath = display(t.config), display(t.skill), display(t.soul)
	return t, nil
}
