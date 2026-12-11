// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fileSandbox creates the allowed/, other/ and allowed/cfg/ test trees.
func fileSandbox(t *testing.T) (allowed, other string) {
	t.Helper()
	base := t.TempDir()
	allowed = filepath.Join(base, "allowed")
	other = filepath.Join(base, "other")
	cfg := filepath.Join(allowed, "cfg")
	for _, d := range []string{filepath.Join(allowed, "sub"), other, cfg} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(allowed, "note.txt"), "the code word is ZEBRA")
	write(filepath.Join(allowed, "sub", "report-2026.md"), "# report")
	write(filepath.Join(allowed, "big.txt"), strings.Repeat("a", fileReadLimit+5000))
	write(filepath.Join(allowed, "bin.dat"), "ab\x00cd")
	write(filepath.Join(other, "secret.txt"), "TOP SECRET")
	write(filepath.Join(cfg, "device.key"), "KEY-MATERIAL")
	oldCfg := configDir
	configDir = cfg
	t.Cleanup(func() { configDir = oldCfg })
	return allowed, other
}

func TestResolveAllowed(t *testing.T) {
	allowed, other := fileSandbox(t)
	folders := []string{allowed}
	ok := []string{
		"", ".", "note.txt", filepath.Join(allowed, "note.txt"), filepath.Join(allowed, "sub", "report-2026.md"),
		filepath.Join(allowed, "sub", "..", "note.txt"), `"` + filepath.Join(allowed, "note.txt") + `"`,
	}
	for _, p := range ok {
		if _, err := resolveAllowed(p, folders); err != nil {
			t.Errorf("resolveAllowed(%q) refused, want allowed: %v", p, err)
		}
	}
	bad := []string{
		filepath.Join(other, "secret.txt"), other, filepath.Dir(allowed),
		filepath.Join(allowed, "..", "other", "secret.txt"), `..\other\secret.txt`, "../other/secret.txt",
		allowed + "-evil", filepath.Join(allowed, "cfg", "device.key"), filepath.Join(allowed, "cfg"),
	}
	for _, p := range bad {
		if windowsOnlyPath(p) {
			continue
		}
		if got, err := resolveAllowed(p, folders); err == nil {
			t.Errorf("resolveAllowed(%q) = %q, want refused", p, got)
		}
	}
	if _, err := resolveAllowed(filepath.Join(allowed, "note.txt"), nil); err == nil {
		t.Error("with no folders allowed, everything must be refused")
	}
}

func TestSymlinkCannotLeaveAllowedFolder(t *testing.T) {
	allowed, other := fileSandbox(t)
	link := filepath.Join(allowed, "link")
	if err := os.Symlink(other, link); err != nil {
		t.Skip("symlinks not available here:", err)
	}
	if got, err := resolveAllowed(filepath.Join(link, "secret.txt"), []string{allowed}); err == nil {
		t.Errorf("a link out of the allowed folder was followed: %q", got)
	}
}

func TestChatTools(t *testing.T) {
	allowed, other := fileSandbox(t)
	folders := []string{allowed}
	call := func(name string, args map[string]any) (string, toolStep) {
		return runChatTool(name, args, toolEnv{folders: folders})
	}

	out, st := call("read_file", map[string]any{"path": filepath.Join(allowed, "note.txt")})
	if !st.OK || !strings.Contains(out, "ZEBRA") {
		t.Errorf("read_file allowed file: ok=%v out=%q", st.OK, out)
	}
	out, st = call("read_file", map[string]any{"path": filepath.Join(other, "secret.txt")})
	if st.OK || strings.Contains(out, "TOP SECRET") {
		t.Errorf("read_file outside: ok=%v out=%q", st.OK, out)
	}
	out, st = call("read_file", map[string]any{"path": filepath.Join(allowed, "cfg", "device.key")})
	if st.OK || strings.Contains(out, "KEY-MATERIAL") {
		t.Errorf("read_file of the config folder must be refused: ok=%v out=%q", st.OK, out)
	}
	out, st = call("read_file", map[string]any{"path": filepath.Join(allowed, "big.txt")})
	if !st.OK || len(out) > fileReadLimit+300 || !strings.Contains(out, "only the first") {
		t.Errorf("read_file big: ok=%v len=%d", st.OK, len(out))
	}
	if _, st = call("read_file", map[string]any{"path": filepath.Join(allowed, "bin.dat")}); st.OK {
		t.Error("read_file must refuse a binary file")
	}
	if _, st = call("read_file", map[string]any{"path": allowed}); st.OK {
		t.Error("read_file must refuse a folder")
	}

	out, st = call("list_folder", map[string]any{"path": allowed})
	if !st.OK || !strings.Contains(out, "note.txt") || !strings.Contains(out, "[folder] sub") {
		t.Errorf("list_folder: ok=%v out=%q", st.OK, out)
	}
	out, st = call("list_folder", map[string]any{})
	if !st.OK || !strings.Contains(out, allowed) {
		t.Errorf("list_folder with no path should name the allowed folders: %q", out)
	}
	if _, st = call("list_folder", map[string]any{"path": other}); st.OK {
		t.Error("list_folder outside must be refused")
	}

	out, st = call("find_files", map[string]any{"query": "REPORT"})
	if !st.OK || !strings.Contains(out, "report-2026.md") {
		t.Errorf("find_files: ok=%v out=%q", st.OK, out)
	}
	out, _ = call("find_files", map[string]any{"query": "device"})
	if strings.Contains(out, "device.key") {
		t.Errorf("find_files must not reveal the config folder: %q", out)
	}
	out, _ = call("find_files", map[string]any{"query": "secret"})
	if strings.Contains(out, "secret.txt") {
		t.Errorf("find_files must not look outside: %q", out)
	}
	if _, st = call("delete_file", map[string]any{"path": filepath.Join(allowed, "note.txt")}); st.OK {
		t.Error("an unknown tool must fail")
	}
	if _, err := os.Stat(filepath.Join(allowed, "note.txt")); err != nil {
		t.Error("nothing may be changed on disk")
	}
}

func TestAccessSettings(t *testing.T) {
	allowed, other := fileSandbox(t)
	oldRoot := root
	root = allowed
	t.Cleanup(func() { root = oldRoot })

	if c := loadAccess(); !c.Enabled || !c.Plypad || len(c.Folders) != 0 || len(c.pool()) != 1 || !samePath(c.pool()[0], allowed) {
		t.Fatalf("default access = %+v, want the Plypad folder only", c)
	}
	post := func(body string, tunnel bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/chat/access", strings.NewReader(body))
		if tunnel {
			r.Header.Set("X-WebRTC-Auth", "x")
		}
		w := httptest.NewRecorder()
		handleChatAccess(w, r)
		return w
	}
	js := func(s string) string { return strings.ReplaceAll(s, `\`, `\\`) }

	if w := post(`{"enabled":true,"plypad":true,"folders":["`+js(other)+`"]}`, true); w.Code != http.StatusForbidden {
		t.Errorf("a change through the tunnel got %d, want 403", w.Code)
	}
	if c := loadAccess(); len(c.Folders) != 0 || !c.Enabled {
		t.Errorf("a refused change still altered the settings: %+v", c)
	}
	if w := post(`{"enabled":true,"plypad":true,"folders":["`+js(other)+`","`+js(other)+`","`+js(allowed)+`"]}`, false); w.Code != 200 {
		t.Fatalf("local change got %d: %s", w.Code, w.Body)
	}
	c := loadAccess()
	if len(c.Folders) != 1 || !samePath(c.Folders[0], resolveRealpath(other)) || !c.Plypad || len(c.pool()) != 2 {
		t.Errorf("after the local change: %+v", c)
	}
	for _, bad := range []string{`relative\path`, filepath.Join(other, "nope"), filepath.Join(allowed, "note.txt"), filepath.Join(allowed, "cfg")} {
		w := post(`{"enabled":true,"plypad":true,"folders":["`+js(bad)+`"]}`, false)
		after := loadAccess()
		if !strings.Contains(w.Body.String(), `"error"`) || len(after.Folders) != 1 {
			t.Errorf("folder %q: want an error and no change, got %d %s / %+v", bad, w.Code, w.Body, after)
		}
	}
	if w := post(`{"enabled":false,"plypad":false,"folders":[]}`, true); w.Code != 200 {
		t.Errorf("remote switch-off got %d: %s", w.Code, w.Body)
	}
	c = loadAccess()
	if c.Enabled || !c.Plypad || len(c.Folders) != 1 || len(c.pool()) != 0 {
		t.Errorf("after the remote switch-off: %+v (only `enabled` may change)", c)
	}
	if w := post(`{"enabled":true,"plypad":true,"folders":["`+js(other)+`"]}`, true); w.Code != http.StatusForbidden || loadAccess().Enabled {
		t.Errorf("remote switch-on got %d, enabled=%v", w.Code, loadAccess().Enabled)
	}
	if w := post(`{"enabled":true,"plypad":false,"folders":["`+js(other)+`"]}`, false); w.Code != 200 {
		t.Fatalf("local change got %d", w.Code)
	}
	if c = loadAccess(); c.Plypad || len(c.pool()) != 1 || !samePath(c.pool()[0], resolveRealpath(other)) {
		t.Errorf("with the Plypad switch off: %+v pool=%v", c, c.pool())
	}
	r := httptest.NewRequest("GET", "/api/chat/access", nil)
	r.Header.Set("X-WebRTC-Name", "phone")
	w := httptest.NewRecorder()
	handleChatAccess(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"local":false`) {
		t.Errorf("GET through the tunnel: %d %s", w.Code, w.Body)
	}
}

func TestAccessFileFromBeforeThePlypadSwitch(t *testing.T) {
	allowed, other := fileSandbox(t)
	oldRoot := root
	root = allowed
	t.Cleanup(func() { root = oldRoot })
	js := func(s string) string { return strings.ReplaceAll(s, `\`, `\\`) }
	write := func(body string) {
		if err := os.WriteFile(accessFile(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"enabled":true,"folders":["` + js(allowed) + `","` + js(other) + `"]}`)
	if c := loadAccess(); !c.Plypad || len(c.Folders) != 1 || !samePath(c.Folders[0], other) {
		t.Errorf("old file that listed the Plypad folder: %+v", c)
	}
	write(`{"enabled":true,"folders":["` + js(other) + `"]}`)
	if c := loadAccess(); c.Plypad || len(c.Folders) != 1 {
		t.Errorf("old file without the Plypad folder: %+v (it must stay unavailable)", c)
	}
}

func TestChosenFolders(t *testing.T) {
	allowed, other := fileSandbox(t)
	oldRoot := root
	root = allowed
	t.Cleanup(func() { root = oldRoot })
	third := filepath.Join(filepath.Dir(allowed), "third")
	c := accessConfig{Enabled: true, Plypad: true, Folders: []string{other}}

	check := func(name string, got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Errorf("%s: got %v, want %v", name, got, want)
			return
		}
		for i := range want {
			if !samePath(got[i], want[i]) {
				t.Errorf("%s: got %v, want %v", name, got, want)
			}
		}
	}
	check("a chat that has not chosen", chosenFolders(c, nil), allowed)
	check("Plypad only", chosenFolders(c, &chatFiles{Plypad: true}), allowed)
	check("the other folder only", chosenFolders(c, &chatFiles{Folders: []string{other}}), other)
	check("both", chosenFolders(c, &chatFiles{Plypad: true, Folders: []string{other}}), allowed, other)
	check("nothing chosen", chosenFolders(c, &chatFiles{}))
	check("a folder that is not available is ignored", chosenFolders(c, &chatFiles{Folders: []string{third, other}}), other)
	check("the Plypad folder smuggled in as a list entry is ignored", chosenFolders(accessConfig{Enabled: true, Plypad: false, Folders: []string{other}}, &chatFiles{Plypad: true, Folders: []string{allowed}}))
	check("master switch off", chosenFolders(accessConfig{Enabled: false, Plypad: true, Folders: []string{other}}, &chatFiles{Plypad: true, Folders: []string{other}}))
}

func TestParseTextToolCalls(t *testing.T) {
	yes := map[string]int{
		`{"name": "list_folder", "arguments": {"path": ""}}`:                                                     1,
		`{"name": "list_folder", "arguments": {}}`:                                                               1,
		"```json\n{\"name\": \"read_file\", \"arguments\": {\"path\": \"C:\\\\a.txt\"}}\n```":                    1,
		`<tool_call>{"name":"find_files","arguments":{"query":"pdf"}}</tool_call>`:                               1,
		`{"name":"find_files","parameters":{"query":"pdf"}}`:                                                     1,
		`{"name":"read_file","arguments":"{\"path\":\"x\"}"}`:                                                    1,
		"{\"name\":\"list_folder\",\"arguments\":{}}\n{\"name\":\"find_files\",\"arguments\":{\"query\":\"a\"}}": 2,
		`[{"name":"list_folder","arguments":{}},{"name":"read_file","arguments":{"path":"x"}}]`:                  2,
	}
	for in, n := range yes {
		if got := parseTextToolCalls(in); len(got) != n {
			t.Errorf("parseTextToolCalls(%q) = %d calls, want %d", in, len(got), n)
		}
	}
	no := []string{
		"", "Hello", `{"answer": 42}`, `{"name": "delete_file", "arguments": {"path": "x"}}`,
		`{"name": "list_folder", "arguments": {}} and then some words`, `Sure: {"name": "list_folder", "arguments": {}}`,
		`{"name": "list_folder", "arguments": [1,2]}`, "```python\nprint(1)\n```", `{"name": "list_folder"`,
	}
	for _, in := range no {
		if got := parseTextToolCalls(in); got != nil {
			t.Errorf("parseTextToolCalls(%q) = %v, want nil", in, got)
		}
	}
	if c := parseTextToolCalls(`{"name":"read_file","arguments":{"path":"C:\\x\\a.txt"}}`); len(c) != 1 || c[0].Function.Arguments["path"] != `C:\x\a.txt` {
		t.Errorf("arguments not carried over: %+v", c)
	}
	for in, want := range map[string]bool{"": true, "  {": true, `{"name"`: true, "``": true, "```json\n{": true, "<tool": true, "Hello": false, "```python": false, "The answer": false} {
		if mayBeTextToolCall(in) != want {
			t.Errorf("mayBeTextToolCall(%q) = %v, want %v", in, !want, want)
		}
	}
}

func TestTextToolMarkers(t *testing.T) {
	if got := parseTextToolCalls("<tools>\n{\"name\": \"list_folder\", \"arguments\": {\"path\": \"C:\\\\x\"}}\n</tools>"); len(got) != 1 {
		t.Errorf("<tools> block not recognised: %v", got)
	}
	if got := parseTextToolCalls("\n{\"name\": \"find_files\", \"arguments\": {\"query\": \"a\"}}"); len(got) != 1 {
		t.Errorf("bare call after a newline not recognised: %v", got)
	}
	for in, want := range map[string]int{
		"Let me look:\n<tools>{": 13, "text <tool_call>": 5, "plain answer": -1, "see:\n{\"name\": \"x\"": 4, "a {\"name\" b": -1,
	} {
		if got := textToolMarker(in); got != want {
			t.Errorf("textToolMarker(%q) = %d, want %d", in, got, want)
		}
	}
	for in, want := range map[string]int{"hello": 0, "hello <": 1, "hello <too": 4, "hello\n": 1, "hello\n{\"na": 5, "x ``": 2, "done.": 0} {
		if got := markerOverlap(in); got != want {
			t.Errorf("markerOverlap(%q) = %d, want %d", in, got, want)
		}
	}
}

// Write and edit calls written as text are recognised.
func TestTextToolCallForWritingIsRecognised(t *testing.T) {
	text := "{\"name\": \"write_file\", \"parameters\": {\"path\":\"C:\\\\Users\\\\x\\\\Plypad\\\\aaa\\\\example.html\", \"content\": \"<!DOCTYPE html>\\n<html>\\n\\t<h1>Γειά σου κόσμε!</h1>\\n</html>\"}}"
	calls := parseTextToolCalls(text)
	if len(calls) != 1 || calls[0].Function.Name != "write_file" || calls[0].Function.Arguments["path"] != "C:\\Users\\x\\Plypad\\aaa\\example.html" ||
		!strings.Contains(calls[0].Function.Arguments["content"].(string), "Γειά σου κόσμε!") {
		t.Fatalf("%v", calls)
	}
	if c := parseTextToolCalls(`{"name": "edit_file", "arguments": {"path": "a.txt", "old": "x", "new": "y"}}`); len(c) != 1 || c[0].Function.Name != "edit_file" {
		t.Fatalf("%v", c)
	}
	if c := parseTextToolCalls(`{"name": "delete_file", "parameters": {"path": "a.txt"}}`); c != nil {
		t.Fatalf("an unknown tool was taken for a call: %v", c)
	}
}
