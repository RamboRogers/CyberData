// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

//go:build !cyberdata_nojit && !windows

package extract

import (
	"os"

	"github.com/tetratelabs/wazero"
)

func pdfRuntimeConfig() wazero.RuntimeConfig {
	config := wazero.NewRuntimeConfig()
	// The private cache holds compiled code only, never document data.
	if dir := os.Getenv("CYBERDATA_WASM_CACHE"); dir != "" {
		if cache, err := wazero.NewCompilationCacheWithDir(dir); err == nil {
			config = config.WithCompilationCache(cache)
		}
	}
	return config
}
