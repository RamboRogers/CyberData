// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package agentsetup

import "os"

const defaultMode = 0600

func fileACL(*os.File) (string, error) { return "", nil }
