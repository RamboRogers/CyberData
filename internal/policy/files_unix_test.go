// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package policy

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestSafeOpenRejectsFIFOWithoutWaitingForWriter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pipe.txt")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		fp, _, err := SafeOpenFile(dir, "pipe.txt")
		if fp != nil {
			fp.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != ErrNotRegularFile {
			t.Fatalf("expected non-regular file error, got %v", err)
		}
	case <-time.After(2 * time.Second):
		if f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
		t.Fatal("blocked opening FIFO")
	}
}
