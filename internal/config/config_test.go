// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestJPEGSourceLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, tc := range []struct {
		sampling      string
		general, jpeg int64
	}{
		{"", 8 << 20, 32 << 20},
		{"max_source_bytes: 8388608", 8 << 20, 32 << 20},
		{"max_source_bytes: 1048576", 1 << 20, 1 << 20},
		{"max_source_bytes: 67108864", 64 << 20, 64 << 20},
		{"max_source_bytes: 1048576\n  max_jpeg_source_bytes: 16777216", 1 << 20, 16 << 20},
		{"max_jpeg_source_bytes: 4096", 8 << 20, 4096},
		{"max_jpeg_source_bytes: -1", 8 << 20, 32 << 20},
	} {
		if err := os.WriteFile(path, []byte("sampling:\n  "+tc.sampling+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if s := cfg.Sampling; s.MaxSourceBytes != tc.general || s.JPEGSourceLimit() != tc.jpeg {
			t.Errorf("%q: source limit %d, JPEG limit %d", tc.sampling, s.MaxSourceBytes, s.JPEGSourceLimit())
		}
	}
}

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
