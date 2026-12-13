// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package policy

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// Unix allows mounted shares and resolves the selected root at registration.
func ValidateRootPath(_ string) error { return nil }

func IsLinkOrPlaceholder(info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink != 0
}

// A FIFO substituted after the lstat must not block waiting for a writer.
func openSource(root, rel string) (*os.File, error) {
	return os.OpenFile(filepath.Join(root, rel), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
}

// MountIdentity distinguishes the original volume from an empty mount point.
func MountIdentity(_ string, info os.FileInfo) (string, error) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", os.ErrInvalid
	}
	return fmt.Sprintf("dev:%d", st.Dev), nil
}

func FileIdentity(_ string, info os.FileInfo) (string, error) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", os.ErrInvalid
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino), nil
}

func OpenFileIdentity(_ *os.File, info os.FileInfo) (string, error) {
	return FileIdentity("", info)
}
