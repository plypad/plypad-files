// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// instanceLock holds the lock for the process lifetime.
var instanceLock *os.File

// alreadyRunning reports whether another launcher of this user holds the lock file.
func alreadyRunning() bool {
	dir := appDir()
	_ = os.MkdirAll(dir, 0o700)
	f, err := os.OpenFile(filepath.Join(dir, "launcher.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return false // cannot tell: start anyway
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	instanceLock = f
	return false
}
