// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Listen     string         `yaml:"listen"`
	StateDir   string         `yaml:"state_dir"`
	SocketPath string         `yaml:"socket_path"`
	HTTPMCP    HTTPMCPConfig  `yaml:"http_mcp"`
	Roots      []RootConfig   `yaml:"roots"`
	Scan       ScanConfig     `yaml:"scan"`
	Sampling   SamplingConfig `yaml:"sampling"`
	Models     ModelsConfig   `yaml:"models"`
}

type HTTPMCPConfig struct {
	Enabled       bool     `yaml:"enabled"`
	AuthToken     string   `yaml:"auth_token"`
	OperatorToken string   `yaml:"operator_token"`
	AllowedRoots  []string `yaml:"allowed_roots"`
}

type RootConfig struct {
	ID                string   `yaml:"id"`
	Label             string   `yaml:"label"`
	Path              string   `yaml:"path"`
	ExcludeSubfolders []string `yaml:"exclude_subfolders"`
	AllowContent      bool     `yaml:"allow_content"`
	NamesOnly         bool     `yaml:"names_only"`
}

type ScanConfig struct {
	DailyAt  string `yaml:"daily_at"`
	Timezone string `yaml:"timezone"`
}

type SamplingConfig struct {
	MaxTextTokens  int   `yaml:"max_text_tokens"`
	MaxSourceBytes int64 `yaml:"max_source_bytes"`
	MaxPDFPages    int   `yaml:"max_pdf_pages"`
	RetainSamples  bool  `yaml:"retain_samples"`
}

type ModelsConfig struct {
	Summarizer ModelRoleConfig `yaml:"summarizer"`
	Embeddings ModelRoleConfig `yaml:"embeddings"`
}

type ModelRoleConfig struct {
	ActiveProfile string                        `yaml:"active_profile"`
	Profiles      map[string]ModelProfileConfig `yaml:"profiles"`
}

type ModelProfileConfig struct {
	Adapter    string         `yaml:"adapter"`
	Endpoint   string         `yaml:"endpoint"`
	Model      string         `yaml:"model"`
	Revision   string         `yaml:"revision"`
	Modalities []string       `yaml:"modalities"`
	APIKeyEnv  string         `yaml:"api_key_env"`
	Options    map[string]any `yaml:"options"`
}

func DefaultStateDir() string {
	if env := os.Getenv("CYBERDATA_STATE_DIR"); env != "" {
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "cyberdata")
	}
	return filepath.Join(home, ".local", "state", "cyberdata")
}

func DefaultSocketPath() string {
	if env := os.Getenv("CYBERDATA_SOCKET"); env != "" {
		return env
	}
	// Stable owner-only path across shells and MCP clients (under 104-byte macOS sun_path limit).
	p := filepath.Join(DefaultStateDir(), "cyberdata.sock")
	if len(p) <= 96 {
		return p
	}
	return fmt.Sprintf("/tmp/cyberdata-%d.sock", os.Getuid())
}

func Defaults() *Config {
	return &Config{
		Listen:     "127.0.0.1:8766",
		StateDir:   DefaultStateDir(),
		SocketPath: DefaultSocketPath(),
		Scan: ScanConfig{
			DailyAt:  "03:00",
			Timezone: localTimezone(),
		},
		Sampling: SamplingConfig{
			MaxTextTokens:  2048,
			MaxSourceBytes: 8 * 1024 * 1024,
			MaxPDFPages:    3,
			RetainSamples:  true,
		},
	}
}

func localTimezone() string {
	if tz := os.Getenv("TZ"); tz != "" {
		return tz
	}
	if target, err := os.Readlink("/etc/localtime"); err == nil {
		if idx := strings.Index(target, "zoneinfo/"); idx >= 0 {
			return target[idx+len("zoneinfo/"):]
		}
	}
	return "America/New_York"
}

func Load(path string) (*Config, error) {
	cfg := Defaults()
	if path == "" {
		return cfg, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:8766"
	}
	if cfg.StateDir == "" {
		cfg.StateDir = DefaultStateDir()
	} else {
		cfg.StateDir = ExpandHome(cfg.StateDir)
	}
	if cfg.SocketPath == "" {
		cfg.SocketPath = DefaultSocketPath()
	} else {
		cfg.SocketPath = ExpandHome(cfg.SocketPath)
	}
	if cfg.Scan.DailyAt == "" {
		cfg.Scan.DailyAt = "03:00"
	}
	if cfg.Scan.Timezone == "" {
		cfg.Scan.Timezone = localTimezone()
	}
	if cfg.Sampling.MaxTextTokens <= 0 {
		cfg.Sampling.MaxTextTokens = 2048
	}
	if cfg.Sampling.MaxSourceBytes <= 0 {
		cfg.Sampling.MaxSourceBytes = 8 * 1024 * 1024
	}
	if cfg.Sampling.MaxPDFPages <= 0 {
		cfg.Sampling.MaxPDFPages = 3
	}
	for i := range cfg.Roots {
		cfg.Roots[i].Path = ExpandHome(cfg.Roots[i].Path)
	}
	return cfg, nil
}

func ExpandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
