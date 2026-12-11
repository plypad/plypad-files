// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build darwin

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// On a case-insensitive volume, a path typed in another case must not reach the
// settings folder through a folder the model may read.
func TestSettingsFolderClosedInAnyCase(t *testing.T) {
	home := resolveRealpath(t.TempDir())
	probe := filepath.Join(home, "CaseProbe")
	os.WriteFile(probe, nil, 0o600)
	if _, err := os.Stat(strings.ToLower(probe)); err != nil {
		t.Skip("case-sensitive volume")
	}
	cfg := filepath.Join(home, "Library", "Application Support", "plypad-files")
	os.MkdirAll(cfg, 0o700)
	os.WriteFile(filepath.Join(cfg, "device.key"), []byte("k"), 0o600)
	os.WriteFile(filepath.Join(home, "notes.txt"), []byte("n"), 0o600)
	old := configDir
	configDir = cfg
	t.Cleanup(func() { configDir = old })
	folders := []string{home}

	for _, p := range []string{
		filepath.Join(cfg, "device.key"),
		filepath.Join(home, "Library", "Application Support", "PLYPAD-FILES", "device.key"),
		filepath.Join(home, "LIBRARY", "application support", "Plypad-Files"),
	} {
		if f, _, err := openGuarded(p, folders); err == nil {
			f.Close()
			t.Errorf("opened %q", p[len(home):])
		}
	}
	f, final, err := openGuarded(filepath.Join(home, "NOTES.txt"), folders)
	if err != nil {
		t.Fatalf("a file in an allowed folder: %v", err)
	}
	f.Close()
	if final != filepath.Join(home, "notes.txt") {
		t.Errorf("final path %q, want the stored name", final)
	}
}

func TestSystemInfo(t *testing.T) {
	if sysRAM() == 0 {
		t.Error("sysRAM is 0")
	}
	if free, ok := freeBytes(t.TempDir()); !ok || free == 0 {
		t.Error("freeBytes failed")
	}
	t.Logf("RAM %d GB, GPU %d GB", sysRAM()>>30, sysVRAM()>>30)
}
