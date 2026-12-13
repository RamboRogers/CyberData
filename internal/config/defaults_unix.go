// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func defaultStateDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "cyberdata")
	}
	return filepath.Join(home, ".local", "state", "cyberdata")
}

// SocketPathForStateDir chooses the local socket for an index.
func SocketPathForStateDir(dir string) string {
	// Stable owner-only path across shells and MCP clients (under 104-byte macOS sun_path limit).
	p := filepath.Join(dir, "cyberdata.sock")
	if len(p) <= 96 {
		return p
	}
	return fmt.Sprintf("/tmp/cyberdata-%d.sock", os.Getuid())
}

func systemTimezone() string {
	if target, err := os.Readlink("/etc/localtime"); err == nil {
		if idx := strings.Index(target, "zoneinfo/"); idx >= 0 {
			return target[idx+len("zoneinfo/"):]
		}
	}
	return "Local"
}
