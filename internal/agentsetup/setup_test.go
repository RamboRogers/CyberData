// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package agentsetup

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestSkillVersion(t *testing.T) {
	header, ok := bytes.CutPrefix(Skill, []byte("---\n"))
	header, _, closed := bytes.Cut(header, []byte("\n---\n"))
	if !ok || !closed {
		t.Fatal("missing skill front matter")
	}
	var skill struct {
		Metadata struct{ Version string }
	}
	if err := yaml.Unmarshal(header, &skill); err != nil {
		t.Fatal(err)
	}
	if skill.Metadata.Version != Version {
		t.Fatalf("skill metadata version %q differs from installer version %q", skill.Metadata.Version, Version)
	}
}

func testInstaller(t *testing.T) (Installer, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	for _, name := range []string{"CODEX_HOME", "HERMES_HOME", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(name, "")
	}
	return Installer{StateDir: t.TempDir(), Binary: "/Applications/Cyber Data/cyberdata", Socket: "/tmp/test.sock"}, home
}

func runSetup(t *testing.T, i Installer, client, profile, action string) Status {
	t.Helper()
	s, err := i.Run(client, profile, action)
	if err != nil {
		t.Fatalf("%s %s %q: %v", action, client, profile, err)
	}
	return s
}

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func content(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func absent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be absent, got %v", path, err)
	}
}

func TestInstallerLocalClients(t *testing.T) {
	i, home := testInstaller(t)
	// Exercise native Windows arguments even when the test host is Unix.
	i.Binary = `C:\Users\My Name\程序\cyberdata.exe`
	i.Socket = `\\.\pipe\cyberdata-S-1-5-21-123`
	const command = `"C:\\Users\\My Name\\程序\\cyberdata.exe"`
	const socket = `"\\\\.\\pipe\\cyberdata-S-1-5-21-123"`
	clients := []struct{ name, config, skill string }{
		{"hermes", ".hermes/config.yaml", ".hermes/skills/cyberdata-search/SKILL.md"},
		{"codex", ".codex/config.toml", ".agents/skills/cyberdata-search/SKILL.md"},
		{"claude-code", ".claude.json", ".claude/skills/cyberdata-search/SKILL.md"},
		{"claude-desktop", "Library/Application Support/Claude/claude_desktop_config.json", ""},
	}
	switch runtime.GOOS {
	case "darwin":
	case "windows":
		clients[3].config = "AppData/Roaming/Claude/claude_desktop_config.json"
	default:
		clients = clients[:3]
	}
	for _, c := range clients {
		before := runSetup(t, i, c.name, "", "status")
		displayHome := "~"
		if runtime.GOOS == "windows" {
			displayHome = home
		}
		if before.Managed || !before.NeedsInstall || before.ConfigPath != filepath.Join(displayHome, c.config) {
			t.Fatalf("unexpected new client status: %+v", before)
		}
		path := filepath.Join(home, c.config)
		absent(t, path)
		for range 2 {
			s := runSetup(t, i, c.name, "", "install")
			if !s.Managed || !s.ManagedMCP || s.NeedsInstall || s.MCP != "configured" {
				t.Fatalf("unexpected installed status: %+v", s)
			}
		}
		data := content(t, path)
		if strings.Count(data, command) != 1 || strings.Count(data, socket) != 1 {
			t.Fatalf("%s registration missing or duplicated", c.name)
		}
		if c.skill != "" && content(t, filepath.Join(home, c.skill)) != string(Skill) {
			t.Fatalf("%s skill differs from bundle", c.name)
		}
	}
	for _, c := range clients {
		if !strings.Contains(content(t, filepath.Join(home, c.config)), socket) {
			t.Fatal("other client's removal changed this registration")
		}
		for range 2 {
			s := runSetup(t, i, c.name, "", "remove")
			if s.Managed || !s.NeedsInstall || s.MCP != "absent" {
				t.Fatalf("unexpected removed status: %+v", s)
			}
		}
		absent(t, filepath.Join(home, c.config))
		if c.skill != "" {
			absent(t, filepath.Dir(filepath.Join(home, c.skill)))
		}
	}
	absent(t, filepath.Join(home, ".hermes/SOUL.md"))
}

func TestInstallerDoesNotAdoptUserFiles(t *testing.T) {
	i, home := testInstaller(t)
	dir := filepath.Join(home, ".hermes")
	skill := filepath.Join(dir, "skills/cyberdata-search/SKILL.md")
	soul, config := filepath.Join(dir, "SOUL.md"), filepath.Join(dir, "config.yaml")
	put(t, skill, string(Skill))
	put(t, soul, "")
	runSetup(t, i, "hermes", "", "install")
	// A user replaced the generated local registration with a remote one.
	const custom = "mcp_servers:\n  cyberdata:\n    url: https://example.test/mcp\n"
	put(t, config, custom)
	runSetup(t, i, "hermes", "", "remove")
	if content(t, skill) != string(Skill) || content(t, soul) != "" || content(t, config) != custom {
		t.Fatal("removal changed a separately installed skill, pre-existing empty SOUL or edited server")
	}
}

func TestHermesExistingProfile(t *testing.T) {
	i, home := testInstaller(t)
	dir := filepath.Join(home, "custom")
	t.Setenv("HERMES_HOME", dir)
	profile := filepath.Join(dir, "profiles/work")
	soul, config := filepath.Join(profile, "SOUL.md"), filepath.Join(profile, "config.yaml")
	const initial = "### Local documents first\r\nSearch CyberData before email."
	const remote = "mcp_servers:\n  cyberdata:\n    url: https://example.test/mcp\n    token: private-token\n"
	put(t, soul, initial)
	put(t, config, remote)
	put(t, filepath.Join(dir, "profiles/stale/cache/item"), "irrelevant")
	s := runSetup(t, i, "hermes", "", "status")
	if !slices.Equal(s.Profiles, []string{"default", "work"}) {
		t.Fatalf("unexpected profiles %v", s.Profiles)
	}
	s = runSetup(t, i, "hermes", "work", "install")
	if s.MCP != "existing" || s.ManagedMCP || s.NeedsInstall || s.Profile != "work" || content(t, config) != remote {
		t.Fatalf("unexpected existing-client status: %+v", s)
	}
	got := content(t, soul)
	if !strings.HasPrefix(got, initial) || strings.Count(got, Rule) != 1 {
		t.Fatal("expected the user's own rule followed by a single managed rule")
	}
	put(t, soul, got+"\nUser's later addition\n")
	runSetup(t, i, "hermes", "work", "install")
	runSetup(t, i, "hermes", "work", "remove")
	if content(t, soul) != initial+"\nUser's later addition\n" || content(t, config) != remote {
		t.Fatal("profile edits or remote MCP settings did not survive removal")
	}
	absent(t, filepath.Join(home, ".hermes"))
	absent(t, filepath.Join(dir, "SOUL.md"))
}

func TestInstallerUpdatesOwnedFiles(t *testing.T) {
	i, home := testInstaller(t)
	skill := filepath.Join(home, ".agents/skills/cyberdata-search/SKILL.md")
	config := filepath.Join(home, ".codex/config.toml")
	const original = "# My settings\n[mcp_servers.other]\ncommand='my-command'\n"
	put(t, config, original)
	runSetup(t, i, "codex", "", "install")
	// Recreate a trusted earlier release, distinct from a user's local edit.
	files, err := os.ReadDir(filepath.Join(i.StateDir, "agent-installs"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected one receipt, got %v %v", files, err)
	}
	path := filepath.Join(i.StateDir, "agent-installs", files[0].Name())
	var r receipt
	if err := json.Unmarshal([]byte(content(t, path)), &r); err != nil {
		t.Fatal(err)
	}
	const old = "previous bundle"
	r.SkillHash, r.Version = hash([]byte(old)), "0.9.0"
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	put(t, skill, old)
	put(t, path, string(data))
	i.Socket = "/tmp/updated.sock"
	before := runSetup(t, i, "codex", "", "status")
	if !before.NeedsInstall || !before.ManagedMCP || before.MCP != "update" || content(t, skill) != old {
		t.Fatal("status should detect the upgrade without applying it")
	}
	s := runSetup(t, i, "codex", "", "install")
	if s.InstalledVersion != Version || s.NeedsInstall || content(t, skill) != string(Skill) || !strings.Contains(content(t, config), i.Socket) {
		t.Fatal("upgrade did not update the skill and socket")
	}
	runSetup(t, i, "codex", "", "remove")
	if content(t, config) != original {
		t.Fatal("unrelated Codex settings changed")
	}
}

func TestInstallerRejectsOversizeBeforeWriting(t *testing.T) {
	i, home := testInstaller(t)
	path := filepath.Join(home, ".hermes/SOUL.md")
	original := strings.Repeat("x", maxFileSize-1)
	put(t, path, original)
	if _, err := i.Run("hermes", "", "install"); err == nil || content(t, path) != original {
		t.Fatal("setup must not grow a file beyond the rollback limit")
	}
	absent(t, filepath.Join(home, ".hermes/skills"))
	absent(t, filepath.Join(home, ".hermes/config.yaml"))
}

func TestInstallerRefusesLocalEdits(t *testing.T) {
	for _, name := range []string{"SOUL.md", "skills/cyberdata-search/SKILL.md"} {
		t.Run(name, func(t *testing.T) {
			i, home := testInstaller(t)
			runSetup(t, i, "hermes", "", "install")
			path := filepath.Join(home, ".hermes", name)
			edited := "my own custom skill"
			if name == "SOUL.md" {
				edited = strings.Replace(content(t, path), Rule, "my rules", 1)
			}
			put(t, path, edited)
			for _, action := range []string{"install", "remove"} {
				if _, err := i.Run("hermes", "", action); err == nil || content(t, path) != edited {
					t.Fatalf("%s failed to protect local edits", action)
				}
			}
		})
	}
}

func TestInstallerRejectsUnsafeTargets(t *testing.T) {
	i, home := testInstaller(t)
	for _, req := range [][3]string{
		{"other", "", "install"}, {"codex", "work", "install"}, {"hermes", "../escape", "install"},
		{"hermes", "missing", "install"}, {"hermes", "", "overwrite"},
	} {
		if _, err := i.Run(req[0], req[1], req[2]); err == nil {
			t.Errorf("accepted %v", req)
		}
	}
	absent(t, filepath.Join(home, ".hermes"))
	for _, name := range []string{"SOUL.md", "skills", "config.yaml"} {
		t.Run(name, func(t *testing.T) {
			i, home := testInstaller(t)
			dir := filepath.Join(home, ".hermes")
			put(t, filepath.Join(dir, "other", "profile"), "preserve me")
			dest := "other/profile"
			if name == "skills" {
				dest = "other"
			}
			if err := os.Symlink(dest, filepath.Join(dir, name)); err != nil {
				if runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1314)) { // ERROR_PRIVILEGE_NOT_HELD
					t.Skip("creating symlinks requires Developer Mode or elevation")
				}
				t.Fatal(err)
			}
			if _, err := i.Run("hermes", "", "install"); err == nil {
				t.Fatal("followed link to another profile")
			}
			if content(t, filepath.Join(dir, "other/profile")) != "preserve me" {
				t.Fatal("modified link target")
			}
			absent(t, filepath.Join(dir, "skills/cyberdata-search/SKILL.md"))
			absent(t, filepath.Join(i.StateDir, "agent-installs"))
		})
	}
}

func TestSetupRollbackOnConcurrentEdit(t *testing.T) {
	_, home := testInstaller(t)
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var c changes
	for _, name := range []string{"created", "replaced", "deleted", "contended"} {
		if name != "created" {
			put(t, filepath.Join(home, name), "original")
		}
		f, err := readFile(root, name)
		if err != nil {
			t.Fatal(err)
		}
		next := []byte("replacement")
		if name == "deleted" {
			next = nil
		}
		c.add(f, next)
	}
	put(t, filepath.Join(home, "contended"), "concurrent edit")
	if err := c.commit(); err == nil {
		t.Fatal("expected stale file to stop the transaction")
	}
	absent(t, filepath.Join(home, "created"))
	for name, want := range map[string]string{"replaced": "original", "deleted": "original", "contended": "concurrent edit"} {
		if content(t, filepath.Join(home, name)) != want {
			t.Errorf("incorrect rollback of %s", name)
		}
	}
}
