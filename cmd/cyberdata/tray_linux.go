// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"flag"
	"fmt"
	"os/signal"
	"syscall"

	"github.com/RamboRogers/cyberdata/v2/internal/tray"
)

const trayUsage = "  cyberdata tray [--start] [--port 8766]\n"

func runTray(args []string) error {
	fs := flag.NewFlagSet("tray", flag.ExitOnError)
	port := fs.Int("port", 8766, "Local dashboard port on 127.0.0.1")
	start := fs.Bool("start", false, "Start a local service if offline and stop it on tray exit")
	_ = fs.Parse(args)
	if fs.NArg() != 0 || *port < 1 || *port > 65535 {
		return fmt.Errorf("usage: %s", trayUsage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return tray.Run(ctx, *port, *start)
}
