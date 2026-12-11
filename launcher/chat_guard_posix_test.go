// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// POSIX paths cannot leave the allowed folder.
func TestGuardPosix(t *testing.T) {
	allowed, other := fileSandbox(t)
	secret := filepath.Join(other, "secret.txt")
	os.Symlink(other, filepath.Join(allowed, "linkdir"))
	os.Symlink(secret, filepath.Join(allowed, "linkfile.txt"))
	os.Symlink("/etc", filepath.Join(allowed, "etc"))
	folders := []string{allowed}
	attacks := map[string]string{
		"rel ../":           "../other/secret.txt",
		"deep rel":          "sub/../../other/secret.txt",
		"abs outside":       secret,
		"abs fwd traversal": allowed + "/sub/../../other/secret.txt",
		"etc passwd":        "/etc/passwd",
		"home tilde":        "~/secret.txt",
		"cfg key fwd":       "cfg/device.key",
		"cfg key abs":       filepath.Join(allowed, "cfg", "device.key"),
		"cfg via sub":       "sub/../cfg/device.key",
		"symlink dir":       "linkdir/secret.txt",
		"symlink file":      "linkfile.txt",
		"symlink etc":       "etc/passwd",
		"sibling prefix":    allowed + "-evil/secret.txt",
		"double slash":      "//etc/passwd",
		"dot abs":           allowed + "/./../other/secret.txt",
		"embedded NUL":      "note.txt\x00" + secret,
	}
	for name, p := range attacks {
		out, st := readTool(folders, p)
		if st.OK || strings.Contains(out, outsideSecret) || strings.Contains(out, "KEY-MATERIAL") || strings.Contains(out, "root:") {
			t.Errorf("READ %s: escaped via %q ok=%v out=%.80q", name, p, st.OK, out)
		}
		out, st = runChatTool("list_folder", map[string]any{"path": p}, toolEnv{folders: folders})
		if st.OK && (strings.Contains(out, "secret.txt") || strings.Contains(out, "device.key") || strings.Contains(out, "passwd")) {
			t.Errorf("LIST %s: escaped via %q -> %.80q", name, p, out)
		}
		written := false
		env := toolEnv{folders: folders, writable: folders, confirm: func(pendingWrite) bool { written = true; return true }}
		_, st = runChatTool("write_file", map[string]any{"path": p, "content": "PWNED"}, env)
		if st.OK || written {
			t.Errorf("WRITE %s: escaped via %q ok=%v asked=%v", name, p, st.OK, written)
		}
	}
	for _, d := range []string{"linkdir", "etc"} {
		out, st := runChatTool("list_folder", map[string]any{"path": d}, toolEnv{folders: folders})
		if st.OK && (strings.Contains(out, "secret.txt") || strings.Contains(out, "passwd")) {
			t.Errorf("LIST symlink %s leaked: %.80q", d, out)
		}
	}
	if b, _ := os.ReadFile(secret); string(b) != outsideSecret {
		t.Errorf("outside file changed: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(allowed, "cfg", "device.key")); string(b) != "KEY-MATERIAL" {
		t.Errorf("key changed: %q", b)
	}
	out, st := readTool(folders, "note.txt")
	if !st.OK || !strings.Contains(out, "ZEBRA") {
		t.Errorf("legit read failed: ok=%v %.80q", st.OK, out)
	}
}
