// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build !windows && !linux

package main

import (
	"errors"
	"os"
	"path/filepath"
)

const (
	ollamaExe              = "ollama"
	engineInstallSupported = false // automatic Ollama install is Windows-only
)

// userEnvVar reads the process environment.
func userEnvVar(name string) string { return os.Getenv(name) }

func setUserEnvVar(name, value string) error {
	return errors.New("changing the models folder is supported on Windows only")
}

func sysRAM() uint64                       { return 0 }
func sysVRAM() uint64                      { return 0 }
func freeBytes(path string) (uint64, bool) { return 0, false }
func sysDrives() []driveInfo               { return []driveInfo{} }
func verifyOllamaInstaller(path string) error {
	return errors.New("not supported on this system")
}
func runInstallerSilent(path string) error { return errors.New("not supported on this system") }
func stopOllama()                          {}

func pickFolderDialog() (string, error) { return "", errors.New("not supported on this system") }

// finalPath returns the path of an open file or folder with symlinks resolved.
func finalPath(f *os.File) (string, error) { return filepath.EvalSymlinks(f.Name()) }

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
