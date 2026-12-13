// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEndpointOverrides(t *testing.T) {
	t.Setenv("CYBERDATA_STATE_DIR", "default")
	t.Setenv("CYBERDATA_SOCKET", "")
	if got := DefaultSocketPath(); got != SocketPathForStateDir("default") {
		t.Fatalf("endpoint ignored state directory: %q", got)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, tc := range []struct{ env, extra, want string }{
		// The stdio relay does not read bootstrap YAML. Keep its default
		// reachable for existing configurations with just state_dir set.
		{"", "", SocketPathForStateDir("default")},
		{"override", "", "override"},
		{"override", "socket_path: configured\n", "configured"},
	} {
		t.Setenv("CYBERDATA_SOCKET", tc.env)
		if err := os.WriteFile(path, []byte("state_dir: custom\n"+tc.extra), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.SocketPath != tc.want {
			t.Errorf("endpoint %q, want %q", cfg.SocketPath, tc.want)
		}
	}
}
