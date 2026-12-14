// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package localtls

import (
	"os"
	"syscall"
)

const readFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

func unsafePath(info os.FileInfo, private bool) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Geteuid() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0022 != 0 {
		return true
	}
	return private && (info.Mode().Perm()&0077 != 0 || info.Mode().IsRegular() && st.Nlink != 1)
}

func protectKey(key []byte) ([]byte, error)   { return key, nil }
func unprotectKey(key []byte) ([]byte, error) { return key, nil }
