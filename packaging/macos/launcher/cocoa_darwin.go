// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build darwin

// Native dialogs and the Dock reopen event (cocoa_darwin.m).
//
// Dialogs run in a short-lived child process of this same executable, so they never
// touch the menu bar app's own event loop.
package main

/*
#cgo LDFLAGS: -framework Cocoa -framework Metal
#include <stdlib.h>
char *plypadChooseFolder(const char *message, const char *start);
void plypadAlert(const char *title, const char *text);
unsigned long long plypadGPUWorkingSet(void);
void plypadWatchReopen(void);
*/
import "C"

import (
	"os"
	"os/exec"
	"strings"
	"unsafe"
)

const dialogArg = "--macos-dialog"

// init turns this process into a dialog when started with dialogArg. It runs on the
// main thread, which AppKit requires.
func init() {
	if len(os.Args) != 5 || os.Args[1] != dialogArg {
		return
	}
	a, b := C.CString(os.Args[3]), C.CString(os.Args[4])
	defer C.free(unsafe.Pointer(a))
	defer C.free(unsafe.Pointer(b))
	switch os.Args[2] {
	case "folder":
		if p := C.plypadChooseFolder(a, b); p != nil {
			os.Stdout.WriteString(C.GoString(p) + "\n")
			C.free(unsafe.Pointer(p))
		}
	case "alert":
		C.plypadAlert(a, b)
	}
	os.Exit(0)
}

// chooseFolderDialog shows the system folder picker and returns the chosen folder,
// or "" when the user cancels.
func chooseFolderDialog(message, start string) string {
	out, err := exec.Command(exePath(), dialogArg, "folder", message, start).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(string(out), "\n")
}

// alertDialog shows a warning without waiting for it to be closed.
func alertDialog(title, text string) {
	cmd := exec.Command(exePath(), dialogArg, "alert", title, text)
	if cmd.Start() == nil {
		go func() { _ = cmd.Wait() }()
	}
}

// gpuWorkingSet returns the memory the GPU can use on a Mac with unified memory, else 0.
func gpuWorkingSet() uint64 { return uint64(C.plypadGPUWorkingSet()) }

// watchReopen opens the browser when the app is opened again while it runs.
func watchReopen() { C.plypadWatchReopen() }

//export plypadReopened
func plypadReopened() { openBrowser(localURL) }
