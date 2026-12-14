// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package ipc

import (
	"context"
	"log/slog"
	"runtime"
	"testing"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/indexer"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestLocalStatusRelay(t *testing.T) {
	// A short relative socket stays within the Unix path length limit even
	// when the system's temporary directory already has a long name.
	t.Chdir(t.TempDir())
	cfg := config.Defaults()
	cfg.SocketPath = config.SocketPathForStateDir(".")
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mc := models.NewClient()
	eng := indexer.NewEngine(st, mc, cfg, slog.Default())
	srv := NewServer(service.New(st, mc, eng, cfg), cfg.SocketPath)
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer srv.httpSrv.Close()
	if ln, err := listenLocal(cfg.SocketPath); err == nil {
		ln.Close()
		t.Fatal("replaced a live relay")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := NewClient(cfg.SocketPath)
	defer client.hc.CloseIdleConnections()
	var got service.IndexStatus
	if err := client.Call(ctx, "/rpc/status", nil, &got); err != nil {
		t.Fatal(err)
	}
	if got.Platform != runtime.GOOS || got.SocketPath != cfg.SocketPath {
		t.Fatalf("unexpected relay status: platform %q, endpoint %q", got.Platform, got.SocketPath)
	}
}
