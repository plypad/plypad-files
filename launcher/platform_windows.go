// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

const agentExe = "plypod_agent.exe"

func defaultFolder() string {
	if up := os.Getenv("USERPROFILE"); up != "" {
		return filepath.Join(up, "Plypad")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, "Plypad")
}

// hiddenProcAttr starts child processes without a console window (CREATE_NO_WINDOW).
func hiddenProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}

func openBrowser(url string) {
	_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}
