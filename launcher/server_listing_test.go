// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"testing"
)

func listFolder(t *testing.T, rel string) (names []string, errText string) {
	t.Helper()
	rec := httptest.NewRecorder()
	handleList(rec, httptest.NewRequest("GET", "/api/list?path="+rel, nil))
	if rec.Code != 200 {
		t.Fatalf("list %q: HTTP %d", rel, rec.Code)
	}
	var d struct {
		Entries []entry `json:"entries"`
		Error   string  `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	for _, e := range d.Entries {
		names = append(names, e.Name)
	}
	sort.Strings(names)
	return names, d.Error
}

func TestListingHidesServiceFiles(t *testing.T) {
	dir := resolveRealpath(t.TempDir())
	oldRoot := root
	root = dir
	t.Cleanup(func() { root = oldRoot })

	for _, n := range []string{"photo.jpg", ".DS_Store", "._photo.jpg", "Icon\r", "desktop.ini", "Thumbs.db", ".plypad-upl-1", ".notes"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.Mkdir(filepath.Join(dir, ".Spotlight-V100"), 0o755)

	names, _ := listFolder(t, "")
	want := []string{".notes", "photo.jpg"}
	if len(names) != len(want) || names[0] != want[0] || names[1] != want[1] {
		t.Fatalf("listing = %q, want %q", names, want)
	}

	os.Mkdir(filepath.Join(dir, "album"), 0o755)
	os.WriteFile(filepath.Join(dir, "album", "a.jpg"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, "album", ".DS_Store"), []byte("x"), 0o644)
	var arcs []string
	for _, m := range zipMembers([]string{"album"}) {
		arcs = append(arcs, m.arc)
	}
	sort.Strings(arcs)
	if len(arcs) != 2 || arcs[0] != "album/" || arcs[1] != "album/a.jpg" {
		t.Fatalf("archive members = %q", arcs)
	}
}

func TestWelcomeIgnoresServiceFiles(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Icon\r"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, ".DS_Store"), []byte("x"), 0o644)
	dropWelcome(dir)
	if _, err := os.Stat(filepath.Join(dir, "welcome.txt")); err != nil {
		t.Fatal("welcome.txt was not written into a folder holding only service files")
	}
}

func TestListingExplainsDeniedAccess(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("folder permissions cannot deny reading here")
	}
	dir := resolveRealpath(t.TempDir())
	oldRoot := root
	root = dir
	t.Cleanup(func() { root = oldRoot })

	locked := filepath.Join(dir, "locked")
	os.Mkdir(locked, 0o755)
	os.WriteFile(filepath.Join(locked, "a.txt"), []byte("x"), 0o644)
	if err := os.Chmod(locked, 0o311); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })

	names, errText := listFolder(t, "locked")
	if len(names) != 0 || errText != noAccessText() {
		t.Fatalf("names=%q error=%q", names, errText)
	}
}
