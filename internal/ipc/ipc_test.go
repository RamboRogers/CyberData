// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package ipc

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNewDaemonCannotReplaceLiveSocketOrFile(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "cyberdata-ipc-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "service.sock")
	if err = os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = NewServer(nil, path).Start(t.Context()); err == nil {
		t.Fatal("removed a regular file")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
		t.Fatal("file changed")
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	defer ln.Close()
	if err = NewServer(nil, path).Start(t.Context()); err == nil {
		t.Fatal("replaced a live socket")
	}
	if _, err = os.Lstat(path); err != nil {
		t.Fatal(err)
	}
	ln.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err = NewServer(nil, path).Start(ctx); err != nil {
		t.Fatalf("failed to recover stale socket: %v", err)
	}
	cancel()
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		if _, err = os.Lstat(path); os.IsNotExist(err) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("socket did not close")
}
