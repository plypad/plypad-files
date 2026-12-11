// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build linux

package main

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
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

// sysRAM returns installed memory in bytes (0 when unknown): MemTotal of /proc/meminfo.
func sysRAM() uint64 {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 && fields[0] == "MemTotal:" {
			if kb, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				return kb << 10
			}
		}
	}
	return 0
}

var (
	vramOnce sync.Once
	vramVal  uint64
)

// sysVRAM returns the memory of the largest NVIDIA graphics card in bytes, 0 when unknown.
func sysVRAM() uint64 {
	vramOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=memory.total", "--format=csv,noheader,nounits").Output()
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(out), "\n") {
			if mb, err := strconv.ParseUint(strings.TrimSpace(line), 10, 64); err == nil && mb<<20 > vramVal {
				vramVal = mb << 20
			}
		}
	})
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

// sysDrives returns no drives on Linux.
func sysDrives() []driveInfo { return []driveInfo{} }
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
