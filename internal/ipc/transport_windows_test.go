// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package ipc

import (
	"context"
	"testing"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"golang.org/x/sys/windows"
)

func TestRejectNonlocalPipeNames(t *testing.T) {
	for _, path := range []string{`C:\temp\relay`, `\\host\pipe\relay`, `\\.\pipe\`, `\\.\pipe\..\other`, `\\.\pipe\../other`} {
		if _, err := pipeUser(path); err == nil {
			t.Errorf("accepted %q", path)
		}
	}
}

func TestPipeOwner(t *testing.T) {
	path := config.SocketPathForStateDir(t.TempDir())
	srv := NewServer(nil, path)
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer srv.httpSrv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := dialLocal(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	other, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyPipeOwner(conn, other); err == nil {
		t.Fatal("accepted a pipe owned by another identity")
	}
}
