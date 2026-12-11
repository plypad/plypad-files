// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build darwin

// Start at login through a per-user LaunchAgent.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	loginLabel = "com.plypad.files"
	loginArg   = "--login" // marks a start by launchd at login
)

func loginPlistPath() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(h, "Library", "LaunchAgents", loginLabel+".plist")
}

func loginItemEnabled() bool {
	p := loginPlistPath()
	if p == "" {
		return false
	}
	_, err := os.Stat(p)
	return err == nil
}

// loginPlist starts exe at login and restarts it only after a crash: Quit exits with 0.
func loginPlist(exe, logDir string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>%s</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>ProcessType</key>
	<string>Interactive</string>
	<key>StandardErrorPath</key>
	<string>%s</string>
</dict>
</plist>
`, loginLabel, xmlEsc(exe), loginArg, xmlEsc(filepath.Join(logDir, "launchd.err.log")))
}

// xmlEsc escapes text for a property list.
func xmlEsc(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	return strings.ReplaceAll(s, ">", "&gt;")
}

func currentExe() string {
	exe := exePath()
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return exe
}

// setLoginItem installs or removes the LaunchAgent. Removing it does not stop the
// running app; it only takes effect at the next login.
func setLoginItem(on bool) error {
	plist := loginPlistPath()
	if plist == "" {
		return errors.New("no home folder")
	}
	if !on {
		return os.Remove(plist)
	}
	if translocated() {
		return errors.New("running from a temporary copy of the app")
	}
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(plist, []byte(loginPlist(currentExe(), appDir())), 0o644); err != nil {
		return err
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	_ = exec.Command("/bin/launchctl", "enable", domain+"/"+loginLabel).Run()
	_ = exec.Command("/bin/launchctl", "bootstrap", domain, plist).Run()
	return nil
}

// syncLoginItem points an enabled login item at this copy of the app after it moved.
func syncLoginItem(dir string) {
	if !loginItemEnabled() {
		return
	}
	b, err := os.ReadFile(loginPlistPath())
	if err == nil && strings.Contains(string(b), "<string>"+xmlEsc(currentExe())+"</string>") {
		return
	}
	if err := setLoginItem(true); err != nil {
		logLine(dir, "login item: "+err.Error())
	}
}
