// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package mcpserver

import (
	"os"
	"syscall"
)

func newKeysFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
}

func privateKeysFile(_ *os.File, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1 && stat.Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0077 == 0
}
