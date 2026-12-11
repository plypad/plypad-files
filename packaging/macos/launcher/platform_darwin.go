// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build darwin

// Platform helpers for macOS. Replaces platform_other.go in the macOS build.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const agentExe = "plypod_agent"

func defaultFolder() string {
	h, _ := os.UserHomeDir()
	return filepath.Join(h, "Plypad")
}

func hiddenProcAttr() *syscall.SysProcAttr {
	return nil
}

// openBrowser opens a URL in the default browser, or a folder in Finder.
func openBrowser(url string) {
	cmd := exec.Command("/usr/bin/open", url)
	if cmd.Start() == nil {
		go func() { _ = cmd.Wait() }()
	}
}

// translocated reports whether macOS runs the app from a temporary read-only copy
// (App Translocation), as it does for an app opened from the disk image.
func translocated() bool {
	return strings.Contains(exePath(), "/AppTranslocation/")
}
