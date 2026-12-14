// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

//go:build !linux

package main

import "errors"

const trayUsage = ""

func runTray([]string) error { return errors.New("the tray command requires Linux") }
