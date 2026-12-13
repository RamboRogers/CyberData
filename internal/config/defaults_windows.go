// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func defaultStateDir() string {
	if base := os.Getenv("LOCALAPPDATA"); base != "" {
		return filepath.Join(base, "CyberData")
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, "AppData", "Local", "CyberData")
	}
	return filepath.Join(os.TempDir(), "CyberData")
}

// SocketPathForStateDir derives a short, stable named pipe for each index.
func SocketPathForStateDir(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	id := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(dir))))
	return fmt.Sprintf(`\\.\pipe\cyberdata-%x`, id[:16])
}

func systemTimezone() string {
	return "Local"
}
