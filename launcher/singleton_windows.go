// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build windows

package main

import "golang.org/x/sys/windows"

// singletonMutex is held for the process lifetime.
var singletonMutex windows.Handle

// alreadyRunning reports whether another launcher instance owns the single-instance mutex.
func alreadyRunning() bool {
	name, err := windows.UTF16PtrFromString(`Local\PlypadFilesLauncher`)
	if err != nil {
		return false // don't block startup
	}
	h, err := windows.CreateMutex(nil, false, name)
	singletonMutex = h
	return err == windows.ERROR_ALREADY_EXISTS
}
