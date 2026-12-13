// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func configureSampleHelper(cmd *exec.Cmd) {
	// The helper runs all parsers in-process. CommandContext's default
	// Process.Kill stops the whole operation when its deadline expires.
	// os/exec adds SYSTEMROOT. Leave the WASM cache unset because file
	// mode bits cannot establish whether the cache's Windows ACL is private.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}
