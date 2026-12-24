// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	_ "time/tzdata" // Include IANA schedules even without a system time zone database.

	"gopkg.in/yaml.v3"
)

type Config struct {
	Listen      string            `yaml:"listen"`
	StateDir    string            `yaml:"state_dir"`
	SocketPath  string            `yaml:"socket_path"`
	HTTPMCP     HTTPMCPConfig     `yaml:"http_mcp"`
	RemoteAdmin RemoteAdminConfig `yaml:"remote_admin"`
	Roots       []RootConfig      `yaml:"roots"`
	Scan        ScanConfig        `yaml:"scan"`
	Sampling    SamplingConfig    `yaml:"sampling"`
	Models      ModelsConfig      `yaml:"models"`
}

type RemoteAdminConfig struct {
	KeepLocalDashboard bool   `yaml:"keep_local_dashboard"`
	Enabled            bool   `yaml:"enabled"`
	Listen             string `yaml:"listen"`
	ServerName         string `yaml:"server_name"`
	TLSMode            string `yaml:"tls_mode"`
	TLSCertFile        string `yaml:"tls_cert_file"`
	TLSKeyFile         string `yaml:"tls_key_file"`
	AuthTokenEnv       string `yaml:"auth_token_env"`
}

func (c RemoteAdminConfig) Endpoint() string {
	if !c.Enabled {
		return ""
	}
	return "https://" + HostPort(c.Listen, c.ServerName)
}

type HTTPMCPConfig struct {
	ServerName       string          `yaml:"server_name"`
	TLSMode          string          `yaml:"tls_mode"`
	ManagedKeys      bool            `yaml:"managed_keys"`
	Enabled          bool            `yaml:"enabled"`
	Listen           string          `yaml:"listen"`
	TLSCertFile      string          `yaml:"tls_cert_file"`
	TLSKeyFile       string          `yaml:"tls_key_file"`
	AuthToken        string          `yaml:"auth_token" json:"-"`
	AuthTokenEnv     string          `yaml:"auth_token_env"`
	OperatorToken    string          `yaml:"operator_token" json:"-"`
	OperatorTokenEnv string          `yaml:"operator_token_env"`
	AllowedRoots     []string        `yaml:"allowed_roots"`
	Clients          []HTTPMCPClient `yaml:"clients"`
}

// HTTPMCPClient gives one search key its own folder permissions.
type HTTPMCPClient struct {
	AuthTokenEnv string   `yaml:"auth_token_env"`
	AllowedRoots []string `yaml:"allowed_roots"`
}

func (c HTTPMCPConfig) Endpoint() string {
	if !c.Enabled {
		return ""
	}
	scheme := "http"
	if c.TLSCertFile != "" || c.TLSMode == "auto" {
		scheme = "https"
	}
	return scheme + "://" + HostPort(c.Listen, c.ServerName) + "/mcp"
}

// HostPort uses the configured client-facing TLS name and the actual bound port.
func HostPort(listen, name string) string {
	if name != "" {
		if _, port, err := net.SplitHostPort(listen); err == nil {
			return net.JoinHostPort(name, port)
		}
	}
	return listen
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

const defaultSourceBytes = 8 << 20

type SamplingConfig struct {
	FFmpegPath         string `yaml:"ffmpeg_path"`
	MaxTextTokens      int    `yaml:"max_text_tokens"`
	MaxSourceBytes     int64  `yaml:"max_source_bytes"`
	MaxJPEGSourceBytes int64  `yaml:"max_jpeg_source_bytes"`
	MaxPDFPages        int    `yaml:"max_pdf_pages"`
	RetainSamples      bool   `yaml:"retain_samples"`
}

// JPEGSourceLimit includes the metadata pass. Keep a legacy custom read
// limit unless the operator explicitly sets a separate JPEG allowance.
func (s SamplingConfig) JPEGSourceLimit() int64 {
	if s.MaxJPEGSourceBytes > 0 {
		return s.MaxJPEGSourceBytes
	}
	if s.MaxSourceBytes > 0 && s.MaxSourceBytes != defaultSourceBytes {
		return s.MaxSourceBytes
	}
	return 32 << 20
}

type ModelsConfig struct {
	Summarizer ModelRoleConfig `yaml:"summarizer"`
	Embeddings ModelRoleConfig `yaml:"embeddings"`
}

type ModelRoleConfig struct {
	ActiveProfile    string                        `yaml:"active_profile"`
	FallbackProfiles []string                      `yaml:"fallback_profiles"`
	Profiles         map[string]ModelProfileConfig `yaml:"profiles"`
}

type ModelProfileConfig struct {
	Adapter    string         `yaml:"adapter"`
	Endpoint   string         `yaml:"endpoint"`
	Model      string         `yaml:"model"`
	Revision   string         `yaml:"revision"`
	Modalities []string       `yaml:"modalities"`
	APIKey     string         `yaml:"api_key" json:"-"`
	APIKeyEnv  string         `yaml:"api_key_env"`
	Limits     map[string]any `yaml:"limits"`
	Options    map[string]any `yaml:"options"`
}

// ValidModelAPIKey checks that a literal key is safe to send as a bearer token.
func ValidModelAPIKey(key string) bool {
	if len(key) == 0 || len(key) > 4096 {
		return false
	}
	for i := range len(key) {
		if key[i] < '!' || key[i] > '~' {
			return false
		}
	}
	return true
}

func DefaultStateDir() string {
	if env := os.Getenv("CYBERDATA_STATE_DIR"); env != "" {
		return env
	}
	return defaultStateDir()
}

func DefaultSocketPath() string {
	if env := os.Getenv("CYBERDATA_SOCKET"); env != "" {
		return env
	}
	return SocketPathForStateDir(DefaultStateDir())
}

func Defaults() *Config {
	return &Config{
		Listen:      "127.0.0.1:8766",
		HTTPMCP:     HTTPMCPConfig{Listen: "127.0.0.1:8767"},
		RemoteAdmin: RemoteAdminConfig{Listen: "127.0.0.1:8768", AuthTokenEnv: "CYBERDATA_ADMIN_KEY"},
		StateDir:    DefaultStateDir(),
		SocketPath:  DefaultSocketPath(),
		Scan: ScanConfig{
			DailyAt:  "03:00",
			Timezone: localTimezone(),
		},
		Sampling: SamplingConfig{
			MaxTextTokens:  2048,
			MaxSourceBytes: defaultSourceBytes,
			MaxPDFPages:    3,
			RetainSamples:  true,
		},
	}
}

func localTimezone() string {
	if tz := os.Getenv("TZ"); tz != "" {
		return tz
	}
	return systemTimezone()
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
	if path := cfg.Sampling.FFmpegPath; path != "" {
		path = ExpandHome(path)
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("sampling.ffmpeg_path must be an absolute path")
		}
		cfg.Sampling.FFmpegPath = path
	}
	if cfg.Sampling.MaxTextTokens <= 0 {
		cfg.Sampling.MaxTextTokens = 2048
	}
	if cfg.Sampling.MaxSourceBytes <= 0 {
		cfg.Sampling.MaxSourceBytes = defaultSourceBytes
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
	if p == "~" || len(p) >= 2 && p[0] == '~' && os.IsPathSeparator(p[1]) {
		if home, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
