// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package indexer

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

func configureSampleHelper(cmd *exec.Cmd) {
	// Cancel all work in the isolated process group together.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	if base, err := os.UserCacheDir(); err == nil {
		dir := filepath.Join(base, "cyberdata", "wasm")
		if os.MkdirAll(dir, 0700) == nil {
			if info, err := os.Lstat(dir); err == nil && info.IsDir() && info.Mode().Perm()&0077 == 0 {
				cmd.Env = append(cmd.Env, "CYBERDATA_WASM_CACHE="+dir)
			}
		}
	}
}
