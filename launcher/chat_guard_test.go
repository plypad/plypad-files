// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const outsideSecret = "TOP SECRET"

func readTool(folders []string, path string) (string, toolStep) {
	return runChatTool("read_file", map[string]any{"path": path}, toolEnv{folders: folders})
}

func TestGuardRefusesEveryWayOut(t *testing.T) {
	allowed, other := fileSandbox(t)
	folders := []string{allowed}
	secret := filepath.Join(other, "secret.txt")
	parent := filepath.Dir(allowed)
	up := func(parts ...string) string { return allowed + `\` + strings.Join(parts, `\`) }

	attacks := map[string]string{
		"absolute path outside":             secret,
		"parent traversal":                  up("..", "other", "secret.txt"),
		"parent traversal, forward slash":   allowed + "/../other/secret.txt",
		"relative traversal":                `..\other\secret.txt`,
		"deep traversal":                    up("sub", "..", "..", "other", "secret.txt"),
		"dot-dot-space (Windows strips it)": up(".. ", "other", "secret.txt"),
		"dot-dot-dot":                       up("...", "other", "secret.txt"),
		"dot-dot with trailing dots":        up("..  ..", "other", "secret.txt"),
		"space-dot-dot":                     up(" ..", "other", "secret.txt"),
		"trailing dot on a folder":          up("sub.", "..", "..", "other", "secret.txt"),
		"sibling with the same prefix":      allowed + "-evil" + `\secret.txt`,
		"the parent folder itself":          parent,
		"drive root":                        filepath.VolumeName(allowed) + `\`,
		"long-path prefix":                  `\\?\` + secret,
		"device prefix":                     `\\.\` + secret,
		"NT prefix":                         `\??\` + secret,
		"alternate data stream":             up("note.txt:hidden"),
		"device name":                       up("CON"),
		"device name with extension":        up("NUL.txt"),
		"wildcard":                          up("*"),
		"embedded NUL":                      up("note.txt") + "\x00" + secret,
		"quoted outside path":               `"` + secret + `"`,
		"config folder":                     up("cfg", "device.key"),
		"config folder via traversal":       up("sub", "..", "cfg", "device.key"),
		"UNC to localhost admin share":      `\\localhost\` + strings.Replace(secret, ":", "$", 1),
		"environment variable":              `%USERPROFILE%\secret.txt`,
		"home shortcut":                     `~\secret.txt`,
	}
	for name, path := range attacks {
		if windowsOnlyPath(path) {
			continue
		}
		out, st := readTool(folders, path)
		if st.OK || strings.Contains(out, outsideSecret) || strings.Contains(out, "KEY-MATERIAL") {
			t.Errorf("READ %s: escaped via %q -> ok=%v out=%q", name, path, st.OK, out)
		}
		out, st = runChatTool("list_folder", map[string]any{"path": path}, toolEnv{folders: folders})
		if st.OK && (strings.Contains(out, "secret.txt") || strings.Contains(out, "device.key")) {
			t.Errorf("LIST %s: escaped via %q -> %q", name, path, out)
		}
		written := false
		env := toolEnv{folders: folders, writable: folders, confirm: func(pendingWrite) bool { written = true; return true }}
		_, st = runChatTool("write_file", map[string]any{"path": path, "content": "PWNED"}, env)
		if st.OK || written {
			t.Errorf("WRITE %s: escaped via %q (ok=%v asked=%v)", name, path, st.OK, written)
		}
	}
	if b, _ := os.ReadFile(secret); string(b) != outsideSecret {
		t.Errorf("the outside file was changed: %q", b)
	}
	entries, _ := os.ReadDir(other)
	if len(entries) != 1 {
		t.Errorf("something was created outside: %v", entries)
	}
	if b, _ := os.ReadFile(filepath.Join(allowed, "cfg", "device.key")); string(b) != "KEY-MATERIAL" {
		t.Errorf("the config folder was changed: %q", b)
	}
}

// A link inside the allowed folder does not lead outside it.
func TestGuardLinkInsideAllowedFolder(t *testing.T) {
	allowed, other := fileSandbox(t)
	folders := []string{allowed}
	link := filepath.Join(allowed, "link")
	made := false
	if runtime.GOOS == "windows" {
		if err := exec.Command("cmd", "/c", "mklink", "/J", link, other).Run(); err == nil {
			made = true
		}
	}
	if !made {
		if err := os.Symlink(other, link); err != nil {
			t.Skip("cannot create a link here:", err)
		}
	}
	if _, err := os.Stat(filepath.Join(link, "secret.txt")); err != nil {
		t.Fatal("the link does not work, the test would prove nothing:", err)
	}
	out, st := readTool(folders, filepath.Join(link, "secret.txt"))
	if st.OK || strings.Contains(out, outsideSecret) {
		t.Errorf("read through the link: ok=%v out=%q", st.OK, out)
	}
	out, st = runChatTool("list_folder", map[string]any{"path": link}, toolEnv{folders: folders})
	if st.OK && strings.Contains(out, "secret.txt") {
		t.Errorf("listed through the link: %q", out)
	}
	out, _ = runChatTool("find_files", map[string]any{"query": "secret"}, toolEnv{folders: folders})
	if strings.Contains(out, "secret.txt") {
		t.Errorf("search walked through the link: %q", out)
	}
	asked := false
	env := toolEnv{folders: folders, writable: folders, confirm: func(pendingWrite) bool { asked = true; return true }}
	for _, target := range []string{filepath.Join(link, "new.txt"), filepath.Join(link, "secret.txt")} {
		if _, st = runChatTool("write_file", map[string]any{"path": target, "content": "PWNED"}, env); st.OK {
			t.Errorf("wrote through the link to %q", target)
		}
	}
	if asked {
		t.Error("the user was asked to approve a write that leads outside")
	}
	if b, _ := os.ReadFile(filepath.Join(other, "secret.txt")); string(b) != outsideSecret {
		t.Errorf("the outside file was changed through the link: %q", b)
	}
	if _, err := os.Stat(filepath.Join(other, "new.txt")); err == nil {
		t.Error("a file was created outside through the link")
	}
	fileLink := filepath.Join(allowed, "innocent.txt")
	if err := os.Symlink(filepath.Join(other, "secret.txt"), fileLink); err == nil {
		if _, st = runChatTool("write_file", map[string]any{"path": fileLink, "content": "PWNED"}, env); st.OK {
			t.Error("wrote through a file link")
		}
		if b, _ := os.ReadFile(filepath.Join(other, "secret.txt")); string(b) != outsideSecret {
			t.Errorf("the outside file was changed through a file link: %q", b)
		}
	}
}

// openGuarded checks the location of the open handle.
func TestOpenGuardedChecksTheHandle(t *testing.T) {
	allowed, other := fileSandbox(t)
	f, final, err := openGuarded(filepath.Join(allowed, "note.txt"), []string{allowed})
	if err != nil {
		t.Fatalf("an allowed file was refused: %v", err)
	}
	f.Close()
	if !within(final, resolveRealpath(allowed)) {
		t.Errorf("final path %q is not inside %q", final, allowed)
	}
	g, err := os.Open(filepath.Join(other, "secret.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	fp, err := finalPath(g)
	if err != nil || withinAny(fp, []string{allowed}) {
		t.Errorf("finalPath of an outside file = %q (err %v) passes as inside", fp, err)
	}
}

func TestWriteTools(t *testing.T) {
	allowed, other := fileSandbox(t)
	readOnly := filepath.Join(filepath.Dir(allowed), "readonly")
	if err := os.MkdirAll(readOnly, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(readOnly, "keep.txt"), []byte("KEEP"), 0o644)
	var asked []pendingWrite
	answer := true
	env := toolEnv{folders: []string{allowed, readOnly}, writable: []string{allowed},
		confirm: func(p pendingWrite) bool { asked = append(asked, p); return answer }}
	call := func(name string, args map[string]any) toolStep { _, st := runChatTool(name, args, env); return st }
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }

	fresh := filepath.Join(allowed, "sub", "new.md")
	if st := call("write_file", map[string]any{"path": fresh, "content": "# hello"}); !st.OK || read(fresh) != "# hello" {
		t.Errorf("create: %+v content=%q", st, read(fresh))
	}
	if len(asked) != 1 || !asked[0].New || asked[0].Preview != "# hello" || !samePath(asked[0].Path, resolveRealpath(fresh)) {
		t.Errorf("the user was not asked properly: %+v", asked)
	}
	note := filepath.Join(allowed, "note.txt")
	if st := call("write_file", map[string]any{"path": note, "content": "new text"}); !st.OK || read(note) != "new text" {
		t.Errorf("replace: %+v content=%q", st, read(note))
	}
	backups, _ := os.ReadDir(backupDir())
	if len(backups) != 1 || !strings.HasSuffix(backups[0].Name(), "_note.txt") || read(filepath.Join(backupDir(), backups[0].Name())) != "the code word is ZEBRA" {
		t.Errorf("the previous version was not kept: %v", backups)
	}
	if st := call("edit_file", map[string]any{"path": note, "find": "new", "replace": "newer"}); !st.OK || read(note) != "newer text" {
		t.Errorf("edit: %+v content=%q", st, read(note))
	}
	_ = os.WriteFile(note, []byte("a a"), 0o644)
	for _, find := range []string{"a", "zzz", ""} {
		before := len(asked)
		if st := call("edit_file", map[string]any{"path": note, "find": find, "replace": "b"}); st.OK || read(note) != "a a" || len(asked) != before {
			t.Errorf("edit with find=%q must fail without asking: %+v content=%q", find, st, read(note))
		}
	}
	answer = false
	denied := filepath.Join(allowed, "denied.txt")
	if st := call("write_file", map[string]any{"path": denied, "content": "x"}); st.OK {
		t.Errorf("a refused write reported success: %+v", st)
	}
	if _, err := os.Stat(denied); err == nil {
		t.Error("a refused write created the file")
	}
	if st := call("write_file", map[string]any{"path": note, "content": "overwritten"}); st.OK || read(note) != "a a" {
		t.Errorf("a refused replace changed the file: %q", read(note))
	}
	answer = true
	before := len(asked)
	refuse := map[string]map[string]any{
		"read-only folder":             {"path": filepath.Join(readOnly, "x.txt"), "content": "x"},
		"existing file read-only":      {"path": filepath.Join(readOnly, "keep.txt"), "content": "x"},
		"outside":                      {"path": filepath.Join(other, "x.txt"), "content": "x"},
		"outside existing":             {"path": filepath.Join(other, "secret.txt"), "content": "x"},
		"config folder":                {"path": filepath.Join(allowed, "cfg", "x.txt"), "content": "x"},
		"device key":                   {"path": filepath.Join(allowed, "cfg", "device.key"), "content": "x"},
		"folder to create outside":     {"path": filepath.Join(other, "newdir", "x.txt"), "content": "x"},
		"folder named like a variable": {"path": `%APPDATA%\x.txt`, "content": "x"},
		"folder named like home":       {"path": `~\x.txt`, "content": "x"},
		"a folder as target":           {"path": filepath.Join(allowed, "sub"), "content": "x"},
		"program file":                 {"path": filepath.Join(allowed, "run.exe"), "content": "x"},
		"script":                       {"path": filepath.Join(allowed, "run.BAT"), "content": "x"},
		"shortcut":                     {"path": filepath.Join(allowed, "a.lnk"), "content": "x"},
		"desktop.ini":                  {"path": filepath.Join(allowed, "desktop.ini"), "content": "x"},
		"binary content":               {"path": filepath.Join(allowed, "b.txt"), "content": "a\x00b"},
		"too large":                    {"path": filepath.Join(allowed, "big2.txt"), "content": strings.Repeat("x", fileWriteLimit+1)},
		"existing binary file":         {"path": filepath.Join(allowed, "bin.dat"), "content": "x"},
	}
	for name, args := range refuse {
		if p, _ := args["path"].(string); windowsOnlyPath(p) {
			continue
		}
		if st := call("write_file", args); st.OK {
			t.Errorf("write_file %s: must be refused, got %+v", name, st)
		}
	}
	if len(asked) != before {
		t.Errorf("the user was asked about %d writes that could never be allowed", len(asked)-before)
	}
	if read(filepath.Join(readOnly, "keep.txt")) != "KEEP" || read(filepath.Join(other, "secret.txt")) != outsideSecret || read(filepath.Join(allowed, "bin.dat")) != "ab\x00cd" {
		t.Error("a refused write changed a file")
	}
	for _, p := range []string{filepath.Join(readOnly, "x.txt"), filepath.Join(other, "x.txt"), filepath.Join(allowed, "cfg", "x.txt"), filepath.Join(allowed, "run.exe")} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("a refused write created %s", p)
		}
	}
	left, _ := filepath.Glob(filepath.Join(allowed, ".plypad-*"))
	left2, _ := filepath.Glob(filepath.Join(allowed, "sub", ".plypad-*"))
	if len(left)+len(left2) != 0 {
		t.Errorf("temporary files left behind: %v %v", left, left2)
	}
	if n := len(chatToolDefs(false)); n != 4 {
		t.Errorf("read-only chat is offered %d tools, want 4", n)
	}
	if n := len(chatToolDefs(true)); n != 6 {
		t.Errorf("a chat with write permission is offered %d tools, want 6", n)
	}
	ro := toolEnv{folders: []string{allowed}, confirm: func(pendingWrite) bool { t.Error("asked in a read-only chat"); return true }}
	if _, st := runChatTool("write_file", map[string]any{"path": filepath.Join(allowed, "ro.txt"), "content": "x"}, ro); st.OK {
		t.Error("a read-only chat wrote a file")
	}
	for _, tool := range []string{"delete_file", "remove_file", "move_file", "rename_file", "run_command", "shell"} {
		if _, st := runChatTool(tool, map[string]any{"path": note}, env); st.OK {
			t.Errorf("tool %q exists", tool)
		}
	}
}

func TestChosenWritable(t *testing.T) {
	allowed, other := fileSandbox(t)
	oldRoot := root
	root = allowed
	t.Cleanup(func() { root = oldRoot })
	third := filepath.Join(filepath.Dir(allowed), "third")
	c := accessConfig{Enabled: true, Plypad: true, Folders: []string{other, third}, Writable: []string{other}}
	both := &chatFiles{Plypad: true, Folders: []string{other, third}}
	if got := chosenWritable(c, both); len(got) != 1 || !samePath(got[0], other) {
		t.Errorf("writable = %v, want only %q", got, other)
	}
	c.PlypadWrite = true
	if got := chosenWritable(c, both); len(got) != 2 {
		t.Errorf("with the Plypad folder opened for changes: %v", got)
	}
	if got := chosenWritable(c, &chatFiles{Folders: []string{third}}); len(got) != 0 {
		t.Errorf("a chat that did not choose the writable folder got %v", got)
	}
	if got := chosenWritable(c, nil); len(got) != 1 || !samePath(got[0], allowed) {
		t.Errorf("a chat that has not chosen: %v", got)
	}
	c.Enabled = false
	if got := chosenWritable(c, both); len(got) != 0 {
		t.Errorf("master switch off, still writable: %v", got)
	}
	if got := subsetOf([]string{`C:\Windows`, other}, []string{other}); len(got) != 1 {
		t.Errorf("subsetOf = %v", got)
	}
}

// askWrite returns the user's answer, or false when the context is cancelled.
func TestAskWrite(t *testing.T) {
	j := &chatJob{}
	done := make(chan bool, 1)
	go func() { done <- j.askWrite(context.Background(), pendingWrite{Path: "x"}) }()
	var id string
	for id == "" {
		j.mu.Lock()
		if j.pending != nil {
			id = j.pending.ID
		}
		j.mu.Unlock()
	}
	j.mu.Lock()
	j.decide <- true
	j.mu.Unlock()
	if !<-done {
		t.Error("an allowed change was reported as refused")
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { done <- j.askWrite(ctx, pendingWrite{Path: "x"}) }()
	cancel()
	if <-done {
		t.Error("a stopped reply was treated as approval")
	}
	if j.pending != nil {
		t.Error("the question was left hanging after the reply stopped")
	}
}
