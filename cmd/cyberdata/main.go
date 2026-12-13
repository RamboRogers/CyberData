// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/RamboRogers/cyberdata/internal/config"
	"github.com/RamboRogers/cyberdata/internal/indexer"
	"github.com/RamboRogers/cyberdata/internal/ipc"
	"github.com/RamboRogers/cyberdata/internal/mcpserver"
	"github.com/RamboRogers/cyberdata/internal/models"
	"github.com/RamboRogers/cyberdata/internal/service"
	"github.com/RamboRogers/cyberdata/internal/store"
	"github.com/RamboRogers/cyberdata/internal/version"
	"github.com/RamboRogers/cyberdata/internal/web"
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
	case "mcp":
		if err := runMCP(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "cyberdata mcp: %v\n", err)
			os.Exit(1)
		}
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
  cyberdata serve [--config /path/to/cyberdata.yaml] [--listen 127.0.0.1:8766] [--state-dir /path]
  cyberdata mcp stdio [--socket /path/to/cyberdata.sock]
  cyberdata version
`, version.Current)
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	cfgPath := fs.String("config", "", "Path to bootstrap cyberdata.yaml")
	listenOverride := fs.String("listen", "", "HTTP listen address override")
	stateOverride := fs.String("state-dir", "", "State directory override")
	socketOverride := fs.String("socket", "", "Unix socket path override")
	exitOnStdinClose := fs.Bool("exit-on-stdin-close", false, "Shut down when a supervising process closes stdin")
	_ = fs.Parse(args)

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if *listenOverride != "" {
		cfg.Listen = *listenOverride
	}
	if *stateOverride != "" {
		cfg.StateDir = config.ExpandHome(*stateOverride)
		if cfg.SocketPath == config.DefaultSocketPath() && os.Getenv("CYBERDATA_SOCKET") == "" {
			cfg.SocketPath = filepath.Join(cfg.StateDir, "cyberdata.sock")
		}
	}
	if *socketOverride != "" {
		cfg.SocketPath = config.ExpandHome(*socketOverride)
	}

	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}

	// Acquire single-daemon flock on state directory
	lockFile, err := os.OpenFile(filepath.Join(cfg.StateDir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open lock file: %w", err)
	}
	defer lockFile.Close()
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("another cyberdata daemon is already running for %s", cfg.StateDir)
	}
	defer syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)

	// Reserve the dashboard address before migrating or starting any work.
	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen for dashboard: %w", err)
	}
	defer listener.Close()

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	dbPath := filepath.Join(cfg.StateDir, "cyberdata.db")
	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	mc := models.NewClient()
	eng := indexer.NewEngine(st, mc, cfg, logger)
	svc := service.New(st, mc, eng, cfg)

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

	// Start owner-only Unix socket IPC for `cyberdata mcp stdio`
	ipcSrv := ipc.NewServer(svc, cfg.SocketPath)
	if err := ipcSrv.Start(ctx); err != nil {
		return fmt.Errorf("start ipc socket: %w", err)
	}

	// Start indexer (watcher, cleanup, scheduler, dual-vector worker pool)
	if err := eng.Start(ctx); err != nil {
		return err
	}

	defer func() {
		stop()
		eng.Wait(4 * time.Second)
	}()

	// Start embedded Web Dashboard & API
	webSrv := web.NewServer(svc)
	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           webSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("cyberdata daemon started",
			"dashboard", "http://"+cfg.Listen,
			"socket", cfg.SocketPath,
			"state_dir", cfg.StateDir,
		)
		if err := httpSrv.Serve(listener); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutting down cyberdata daemon")
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutCtx)
	case err := <-errCh:
		return err
	}
}

func runMCP(args []string) error {
	if len(args) < 1 || args[0] != "stdio" {
		return fmt.Errorf("usage: cyberdata mcp stdio [--socket /path/to/cyberdata.sock]")
	}
	fs := flag.NewFlagSet("mcp stdio", flag.ExitOnError)
	sock := fs.String("socket", config.DefaultSocketPath(), "Running daemon Unix socket path")
	_ = fs.Parse(args[1:])

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return mcpserver.RunStdio(ctx, config.ExpandHome(*sock))
}
