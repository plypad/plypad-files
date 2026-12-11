// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build darwin

// Chat platform helpers for macOS. Replaces chat_other.go in the macOS build.
package main

/*
#include <fcntl.h>
#include <sys/param.h>
static int plypad_getpath(int fd, char *buf) { return fcntl(fd, F_GETPATH, buf); }
*/
import "C"

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	ollamaExe              = "ollama"
	engineInstallSupported = false // automatic Ollama install is Windows-only
)

// userEnvVar reads the process environment. "Path" also lists where Ollama.app keeps
// its command-line tool, because an app started from Finder or at login does not get
// the PATH of the user's shell.
func userEnvVar(name string) string {
	if name != "Path" {
		return os.Getenv(name)
	}
	dirs := []string{"/Applications/Ollama.app/Contents/Resources"}
	if h, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(h, "Applications", "Ollama.app", "Contents", "Resources"))
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}

func setUserEnvVar(name, value string) error {
	return errors.New("changing the models folder is supported on Windows only")
}

// sysRAM returns installed memory in bytes (0 when unknown).
func sysRAM() uint64 {
	v, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return 0
	}
	return v
}

var (
	vramOnce sync.Once
	vramVal  uint64
)

// sysVRAM returns the memory Ollama can use on the GPU: on Apple silicon, the Metal
// working set of the unified memory. Ollama runs on the CPU on Intel Macs, so 0 there.
func sysVRAM() uint64 {
	if runtime.GOARCH != "arm64" {
		return 0
	}
	vramOnce.Do(func() { vramVal = gpuWorkingSet() })
	return vramVal
}

// freeBytes: space available to this user on the file system that holds path.
func freeBytes(path string) (uint64, bool) {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil {
		return 0, false
	}
	return st.Bavail * uint64(st.Bsize), true
}

func sysDrives() []driveInfo { return []driveInfo{} }
func verifyOllamaInstaller(path string) error {
	return errors.New("not supported on this system")
}
func runInstallerSilent(path string) error { return errors.New("not supported on this system") }
func stopOllama()                          {}

func pickFolderDialog() (string, error) {
	h, _ := os.UserHomeDir()
	p := chooseFolderDialog("Choose a folder for the model.", h)
	if p == "" {
		return "", errors.New("no folder chosen")
	}
	return p, nil
}

// finalPath returns the path of an open file or folder as the file system stores it.
// On a case-insensitive volume a path typed in another case opens the same file, so
// access checks must compare the stored path, not the one that was asked for.
func finalPath(f *os.File) (string, error) {
	buf := make([]byte, C.MAXPATHLEN)
	if C.plypad_getpath(C.int(f.Fd()), (*C.char)(unsafe.Pointer(&buf[0]))) != 0 {
		return "", errors.New("cannot resolve the path of an open file")
	}
	return C.GoString((*C.char)(unsafe.Pointer(&buf[0]))), nil
}

// protectSecret / revealSecret store the key unencrypted with a "plain:" prefix.
func protectSecret(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	return "plain:" + plain, nil
}

func revealSecret(stored string) (string, error) {
	if stored == "" {
		return "", nil
	}
	if len(stored) > 6 && stored[:6] == "plain:" {
		return stored[6:], nil
	}
	return "", errors.New("unknown key format")
}
