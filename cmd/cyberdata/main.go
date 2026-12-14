// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/indexer"
	"github.com/RamboRogers/cyberdata/v2/internal/ipc"
	"github.com/RamboRogers/cyberdata/v2/internal/mcpserver"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
	"github.com/RamboRogers/cyberdata/v2/internal/version"
	"github.com/RamboRogers/cyberdata/v2/internal/web"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "__sample":
		if err := indexer.RunSampleHelper(os.Stdin, os.Stdout); err != nil {
			os.Exit(1)
		}
	case "serve":
		if err := runServe(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "cyberdata serve: %v\n", err)
			os.Exit(1)
		}
	case "tray":
		if err := runTray(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "cyberdata tray: %v\n", err)
			os.Exit(1)
		}
	case "mcp":
		if err := runMCP(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "cyberdata mcp: %v\n", err)
			os.Exit(1)
		}
	case "keygen":
		key := make([]byte, 32)
		rand.Read(key)
		fmt.Println(hex.EncodeToString(key))
	case "version", "-v", "--version":
		fmt.Printf("cyberdata %s\n", version.Current)
	default:
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `CyberData %s — local vector-first document search & MCP bridge

Usage:
  cyberdata serve [--config FILE] [--listen 127.0.0.1:8766] [--state-dir DIR] [--socket ENDPOINT]
  cyberdata serve --headless HOST
%s  cyberdata mcp stdio [--socket ENDPOINT]
  cyberdata keygen
  cyberdata version

Use --headless with CYBERDATA_ADMIN_KEY for HTTPS administration on 8768 and
MCP on 8767. Manage scoped MCP keys in Remote access. Both listeners are opt-in.
`, version.Current, trayUsage)
}

func adminCredential(cfg config.RemoteAdminConfig) (string, error) {
	if !cfg.Enabled {
		return "", nil
	}
	if strings.HasPrefix(strings.ToUpper(cfg.AuthTokenEnv), "CYBERDATA_MODEL_") {
		return "", fmt.Errorf("remote_admin.auth_token_env cannot use the CYBERDATA_MODEL_ namespace")
	}
	key := os.Getenv(cfg.AuthTokenEnv)
	if len(key) > 1024 || !regexp.MustCompile(`^[a-zA-Z0-9._~+/-]{32,}={0,2}$`).MatchString(key) {
		return "", fmt.Errorf("remote_admin requires a dedicated key of 32 to 1024 characters. Set %s using cyberdata keygen", cfg.AuthTokenEnv)
	}
	return key, nil
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	cfgPath := fs.String("config", "", "Path to cyberdata.yaml (bootstrap, http_mcp and remote_admin)")
	headless := fs.String("headless", "", "Bind HTTPS admin and managed MCP to this IP or hostname using automatic TLS")
	listenOverride := fs.String("listen", "", "Loopback dashboard address override (separate from http_mcp.listen)")
	stateOverride := fs.String("state-dir", "", "State directory override")
	socketOverride := fs.String("socket", "", "Local Unix socket or Windows named pipe override")
	exitOnStdinClose := fs.Bool("exit-on-stdin-close", false, "Shut down when a supervising process closes stdin")
	_ = fs.Parse(args)

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if *headless != "" {
		if cfg.RemoteAdmin.Enabled || cfg.HTTPMCP.Enabled {
			return fmt.Errorf("use --headless or explicit remote_admin and http_mcp listeners, not both")
		}
		cfg.RemoteAdmin = config.RemoteAdminConfig{Enabled: true, Listen: net.JoinHostPort(*headless, "8768"), TLSMode: "auto", AuthTokenEnv: "CYBERDATA_ADMIN_KEY"}
		cfg.HTTPMCP = config.HTTPMCPConfig{Enabled: true, Listen: net.JoinHostPort(*headless, "8767"), TLSMode: "auto", ManagedKeys: true}
	}
	adminToken, err := adminCredential(cfg.RemoteAdmin)
	if err != nil {
		return err
	}
	if *listenOverride != "" {
		cfg.Listen = *listenOverride
	}
	if *stateOverride != "" {
		cfg.StateDir = config.ExpandHome(*stateOverride)
		if cfg.SocketPath == config.DefaultSocketPath() && os.Getenv("CYBERDATA_SOCKET") == "" {
			cfg.SocketPath = config.SocketPathForStateDir(cfg.StateDir)
		}
	}
	if *socketOverride != "" {
		cfg.SocketPath = config.ExpandHome(*socketOverride)
	}

	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}

	// Hold the exclusive lock until the database has closed.
	lockFile, err := os.OpenFile(filepath.Join(cfg.StateDir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open lock file: %w", err)
	}
	defer lockFile.Close()
	if err := lockDaemon(lockFile); err != nil {
		return fmt.Errorf("cannot lock %s (another cyberdata daemon may be running): %w", cfg.StateDir, err)
	}

	// Reserve all addresses before migrating or starting any work.
	var dashboard, remote, admin *httpEndpoint
	// A headless host may have other local users. Avoid a second browser
	// entry point without sign-in unless explicitly requested.
	if !cfg.RemoteAdmin.Enabled || cfg.RemoteAdmin.KeepLocalDashboard {
		dashboard, err = listenDashboard(cfg.Listen)
		if err != nil {
			return fmt.Errorf("listen for dashboard: %w", err)
		}
		defer dashboard.listener.Close()
		cfg.Listen = dashboard.listener.Addr().String()
	} else {
		cfg.Listen = ""
	}

	access := &web.Access{}
	if cfg.HTTPMCP.Enabled {
		remote, err = listenMCP(cfg.HTTPMCP, cfg.StateDir)
		if err != nil {
			return fmt.Errorf("http_mcp: %w", err)
		}
		defer remote.listener.Close()
		cfg.HTTPMCP.Listen = remote.listener.Addr().String()
		cfg.HTTPMCP.TLSMode, cfg.HTTPMCP.ServerName = remote.mode, remote.name
		access.CA = remote.ca
	}
	if cfg.RemoteAdmin.Enabled {
		admin, err = listenAdmin(cfg.RemoteAdmin, cfg.StateDir)
		if err != nil {
			return fmt.Errorf("remote_admin: %w", err)
		}
		defer admin.listener.Close()
		cfg.RemoteAdmin.Listen = admin.listener.Addr().String()
		cfg.RemoteAdmin.TLSMode, cfg.RemoteAdmin.ServerName = admin.mode, admin.name
		if len(admin.ca) > 0 {
			access.CA = admin.ca
		}
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)
	if path := cfg.Sampling.FFmpegPath; path != "" {
		if _, err := exec.LookPath(path); err != nil {
			logger.Warn("FFmpeg unavailable, using media metadata only")
			cfg.Sampling.FFmpegPath = ""
		}
	}

	dbPath := filepath.Join(cfg.StateDir, "cyberdata.db")
	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	mc := models.NewClient()
	eng := indexer.NewEngine(st, mc, cfg, logger)
	svc := service.New(st, mc, eng, cfg)
	var endpoints []*httpEndpoint
	if remote != nil {
		access.Keys, err = mcpserver.NewKeyring(svc, adminToken)
		if err != nil {
			return fmt.Errorf("http_mcp: %w", err)
		}
		remote.server.Handler = access.Keys
		endpoints = append(endpoints, remote)
	}
	if dashboard != nil {
		dashboard.server.Handler = web.NewServer(svc).WithAccess(access).Handler()
		endpoints = append(endpoints, dashboard)
	}
	if admin != nil {
		admin.server.Handler = web.NewRemoteServer(svc, adminToken).WithAccess(access).Handler()
		endpoints = append(endpoints, admin)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if *exitOnStdinClose {
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			stop()
		}()
	}

	if err := svc.BootstrapFromConfig(ctx); err != nil {
		return fmt.Errorf("bootstrap config: %w", err)
	}

	// Start the private local relay for `cyberdata mcp stdio`.
	ipcSrv := ipc.NewServer(svc, cfg.SocketPath)
	if err := ipcSrv.Start(ctx); err != nil {
		return fmt.Errorf("start local relay: %w", err)
	}

	// Start indexer (watcher, cleanup, scheduler, dual-vector worker pool)
	if err := eng.Start(ctx); err != nil {
		return err
	}

	defer func() {
		stop()
		eng.Wait(4 * time.Second)
	}()

	logger.Info("cyberdata daemon started", "socket", cfg.SocketPath, "state_dir", cfg.StateDir)
	if dashboard != nil {
		logger.Info("serving local dashboard", "dashboard", "http://"+cfg.Listen)
	}
	if cfg.HTTPMCP.Enabled {
		logger.Info("serving authenticated MCP", "listener", cfg.HTTPMCP.Endpoint())
	}
	if admin != nil {
		logger.Info("serving authenticated administration", "listener", cfg.RemoteAdmin.Endpoint())
	}
	if len(access.CA) > 0 {
		logger.Info("verify the public CA through a trusted channel", "file", filepath.Join(cfg.StateDir, "tls", "ca.pem"), "sha256", access.Fingerprint())
	}
	return serveHTTP(ctx, endpoints)
}

func runMCP(args []string) error {
	if len(args) < 1 || args[0] != "stdio" {
		return fmt.Errorf("usage: cyberdata mcp stdio [--socket ENDPOINT]")
	}
	fs := flag.NewFlagSet("mcp stdio", flag.ExitOnError)
	sock := fs.String("socket", config.DefaultSocketPath(), "Running daemon's Unix socket or Windows named pipe")
	_ = fs.Parse(args[1:])

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return mcpserver.RunStdio(ctx, config.ExpandHome(*sock))
}
