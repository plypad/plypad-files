// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build !windows

// Platform helpers for non-Windows systems.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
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

// openBrowser opens url with the first available opener, in a new session, and
// waits for the opener to hand it off.
func openBrowser(url string) {
	for _, name := range []string{"xdg-open", "gio", "sensible-browser", "x-www-browser"} {
		if _, err := exec.LookPath(name); err != nil {
			continue
		}
		args := []string{url}
		if name == "gio" {
			args = []string{"open", url}
		}
		cmd := exec.Command(name, args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Run(); err == nil {
			return
		}
	}
}
