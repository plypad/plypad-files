// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build darwin

// Single instance and start-up preparation on macOS. Replaces singleton_other.go.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// instanceLock holds the lock for the process lifetime.
var instanceLock *os.File

// alreadyRunning reports whether another launcher of this user holds the lock file.
// A second copy started by the user opens the running one in the browser. The copy
// that holds the lock prepares the run before main reads the folder setting.
func alreadyRunning() bool {
	dir := appDir()
	_ = os.MkdirAll(dir, 0o700)
	if f, err := os.OpenFile(filepath.Join(dir, "launcher.lock"), os.O_RDWR|os.O_CREATE, 0o600); err == nil {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				if !startedAtLogin() {
					openBrowser("http://127.0.0.1:" + readPortFileWait(dir, 3*time.Second))
				}
				return true
			}
		} else {
			instanceLock = f
		}
	}
	prepareRun(dir)
	return false
}

// startedAtLogin reports whether launchd started this copy at login (see login_darwin.go).
func startedAtLogin() bool {
	for _, a := range os.Args[1:] {
		if a == loginArg {
			return true
		}
	}
	return false
}

// prepareRun stops leftover agents, keeps the login item current and, on the first
// run started by the user, asks which folder to share.
func prepareRun(dir string) {
	if n := stopStrayAgents(); n > 0 {
		logLine(dir, fmt.Sprintf("stopped %d agent(s) left by an earlier run", n))
	}
	firstRun := readTrim(filepath.Join(dir, "folder.txt")) == ""
	switch {
	case translocated():
		if !startedAtLogin() {
			alertDialog("Move Plypad Files to Applications",
				"Drag Plypad Files into the Applications folder and open it from there. "+
					"Opened from the disk image, it cannot start when you log in.")
		}
	case firstRun:
		if err := setLoginItem(true); err != nil {
			logLine(dir, "login item: "+err.Error())
		}
	default:
		syncLoginItem(dir)
	}
	if firstRun && !startedAtLogin() {
		msg := "Choose the folder to share. Everything in it can be opened from your " +
			"plypad.com account on any device while this Mac is on. " +
			"Cancel to use a new Plypad folder in your home folder."
		if p := chooseFolderDialog(msg, filepath.Dir(defaultFolder())); p != "" {
			saveFolder(dir, p)
		}
	}
}

// stopStrayAgents ends agents left running by a launcher that did not exit cleanly.
// Only the lock holder calls it, so every agent found belongs to an earlier run.
func stopStrayAgents() int {
	agent := filepath.Join(filepath.Dir(exePath()), agentExe)
	out, err := exec.Command("/usr/bin/pgrep", "-f", agent).Output()
	if err != nil {
		return 0
	}
	n := 0
	for _, f := range strings.Fields(string(out)) {
		pid, err := strconv.Atoi(f)
		if err != nil || pid <= 1 || pid == os.Getpid() {
			continue
		}
		if syscall.Kill(pid, syscall.SIGTERM) == nil {
			n++
		}
	}
	return n
}
