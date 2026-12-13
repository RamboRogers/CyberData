// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

//go:build cyberdata_nojit || windows

package extract

import "github.com/tetratelabs/wazero"

// The hardened macOS helper cannot execute generated code. Windows helpers
// do not share a disk cache, so avoid compiling PDFium on every page read.
func pdfRuntimeConfig() wazero.RuntimeConfig {
	return wazero.NewRuntimeConfigInterpreter()
}
