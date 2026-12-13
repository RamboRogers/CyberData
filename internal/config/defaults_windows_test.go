// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("LOCALAPPDATA", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CYBERDATA_SOCKET", "")
	t.Setenv("CYBERDATA_STATE_DIR", "")
	t.Setenv("TZ", "")
	cfg := Defaults()
	if cfg.StateDir != filepath.Join(home, "CyberData") || cfg.Scan.Timezone != "Local" {
		t.Fatalf("unexpected defaults: state %q, zone %q", cfg.StateDir, cfg.Scan.Timezone)
	}
	if !strings.HasPrefix(cfg.SocketPath, `\\.\pipe\cyberdata-`) || cfg.SocketPath != SocketPathForStateDir(strings.ToUpper(cfg.StateDir)) || cfg.SocketPath == SocketPathForStateDir(home) {
		t.Fatalf("expected a stable per-index pipe, got %q", cfg.SocketPath)
	}
	if got := ExpandHome(`~\Documents`); got != filepath.Join(home, "Documents") {
		t.Fatalf("got %q expanding home", got)
	}
}
