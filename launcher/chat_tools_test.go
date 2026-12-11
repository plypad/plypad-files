// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func toolSandbox(t *testing.T) (allowed, other string, env *toolEnv, asked *[]pendingWrite, answer *bool) {
	t.Helper()
	allowed, other = fileSandbox(t)
	var a []pendingWrite
	yes := true
	e := toolEnv{folders: []string{allowed}, writable: []string{allowed}, confirm: func(p pendingWrite) bool { a = append(a, p); return yes }}
	return allowed, other, &e, &a, &yes
}

func TestToolsForgiveNamesAndArguments(t *testing.T) {
	allowed, _, env, _, _ := toolSandbox(t)
	out, st := runChatTool("cat", map[string]any{"file_path": filepath.Join(allowed, "note.txt")}, *env)
	if !st.OK || st.Tool != "read_file" || !strings.Contains(out, "ZEBRA") {
		t.Errorf("cat/file_path: %+v %q", st, out)
	}
	if out, st := runChatTool("ls", map[string]any{"directory": allowed}, *env); !st.OK || !strings.Contains(out, "note.txt") {
		t.Errorf("ls/directory: %+v", st)
	}
	if _, st := runChatTool("create_file", map[string]any{"filename": filepath.Join(allowed, "a.txt"), "text": "hi"}, *env); !st.OK || st.Tool != "write_file" {
		t.Errorf("create_file/filename/text: %+v", st)
	}
	if _, st := runChatTool("str_replace", map[string]any{"path": filepath.Join(allowed, "a.txt"), "old_string": "hi", "new_string": "ho"}, *env); !st.OK {
		t.Errorf("str_replace/old_string/new_string: %+v", st)
	}
	if b, _ := os.ReadFile(filepath.Join(allowed, "a.txt")); string(b) != "ho" {
		t.Errorf("content: %q", b)
	}
	if out, st := runChatTool("delete_file", map[string]any{"path": filepath.Join(allowed, "a.txt")}, *env); st.OK || !strings.Contains(out, "unknown tool") || !strings.Contains(out, "write_file") {
		t.Errorf("a tool that does not exist: %+v %q", st, out)
	}
	if _, err := os.Stat(filepath.Join(allowed, "a.txt")); err != nil {
		t.Errorf("an unknown tool deleted a file")
	}
}

func TestToolsFindWhatWasMeant(t *testing.T) {
	allowed, other, env, _, _ := toolSandbox(t)
	name := filepath.Base(allowed)
	for _, asked := range []string{
		"note.txt", "/note.txt", `\note.txt`, name + "/note.txt", "sub/../note.txt",
	} {
		if windowsOnlyPath(asked) {
			continue
		}
		if out, st := runChatTool("read_file", map[string]any{"path": asked}, *env); asked != "sub/../note.txt" && (!st.OK || !strings.Contains(out, "ZEBRA")) {
			t.Errorf("read %q: %+v", asked, st)
		}
	}
	if out, st := runChatTool("read_file", map[string]any{"path": "report-2026.md"}, *env); !st.OK || !strings.Contains(out, "# report") {
		t.Errorf("by name: %+v %q", st, out)
	}
	os.WriteFile(filepath.Join(allowed, "report-2026.md"), []byte("OTHER"), 0o644)
	if out, st := runChatTool("read_file", map[string]any{"path": "report-2026.md"}, *env); !st.OK || !strings.Contains(out, "OTHER") {
		t.Errorf("the file at the place asked for wins: %+v %q", st, out)
	}
	os.Remove(filepath.Join(allowed, "report-2026.md"))
	os.MkdirAll(filepath.Join(allowed, "sub2"), 0o755)
	os.WriteFile(filepath.Join(allowed, "sub2", "report-2026.md"), []byte("SECOND"), 0o644)
	if out, st := runChatTool("read_file", map[string]any{"path": "report-2026.md"}, *env); st.OK || !strings.Contains(out, "several files have that name") {
		t.Errorf("ambiguous name: %+v %q", st, out)
	}
	if out, st := runChatTool("read_file", map[string]any{"path": "file.txt"}, *env); st.OK || !strings.Contains(out, "no such file") || !strings.Contains(out, "note.txt") {
		t.Errorf("missing file: %+v %q", st, out)
	}
	os.WriteFile(filepath.Join(allowed, "secret.txt"), []byte("INSIDE COPY"), 0o644)
	for _, asked := range []string{filepath.Join(other, "secret.txt"), `..\other\secret.txt`, "../other/secret.txt", `%USERPROFILE%\secret.txt`, `~\secret.txt`} {
		if out, st := runChatTool("read_file", map[string]any{"path": asked}, *env); st.OK || strings.Contains(out, "TOP SECRET") || strings.Contains(out, "INSIDE COPY") {
			t.Errorf("outside path %q was answered: %+v %q", asked, st, out)
		}
	}
}

func TestSearchText(t *testing.T) {
	allowed, other, env, _, _ := toolSandbox(t)
	os.WriteFile(filepath.Join(allowed, "sub", "code.py"), []byte("import os\n\ndef Load_Config(path):\n    return 1\n"), 0o644)
	os.MkdirAll(filepath.Join(allowed, ".git"), 0o755)
	os.WriteFile(filepath.Join(allowed, ".git", "x"), []byte("load_config in git internals"), 0o644)
	out, st := runChatTool("search_text", map[string]any{"query": "load_config"}, *env)
	if !st.OK || !strings.Contains(out, "code.py:3: def Load_Config(path):") || strings.Contains(out, ".git") || st.Info != "1 lines in 1 files" {
		t.Errorf("search: %+v %q", st, out)
	}
	if out, st := runChatTool("grep", map[string]any{"pattern": "zebra", "path": "note.txt"}, *env); !st.OK || !strings.Contains(out, "note.txt:1:") {
		t.Errorf("grep in a file: %+v %q", st, out)
	}
	if out, st := runChatTool("search_text", map[string]any{"query": "no such words anywhere"}, *env); !st.OK || !strings.Contains(out, "was not found") {
		t.Errorf("nothing found: %+v %q", st, out)
	}
	for _, q := range []string{"TOP SECRET", "KEY-MATERIAL", "ab"} {
		out, _ := runChatTool("search_text", map[string]any{"query": q}, *env)
		if strings.Contains(out, "secret.txt") || strings.Contains(out, "device.key") || strings.Contains(out, "bin.dat") {
			t.Errorf("search for %q reached where it must not: %q", q, out)
		}
	}
	for _, p := range []string{other, filepath.Join(other, "secret.txt"), `..\other`, filepath.Dir(allowed)} {
		if out, st := runChatTool("search_text", map[string]any{"query": "SECRET", "path": p}, *env); st.OK && strings.Contains(out, "TOP SECRET") {
			t.Errorf("search in %q escaped: %q", p, out)
		}
	}
	if err := os.Symlink(other, filepath.Join(allowed, "link")); err == nil {
		if out, _ := runChatTool("search_text", map[string]any{"query": "SECRET"}, *env); strings.Contains(out, "TOP SECRET") {
			t.Errorf("search followed a link out of the folder: %q", out)
		}
	}
}

func TestWriteCreatesMissingFolders(t *testing.T) {
	allowed, other, env, asked, answer := toolSandbox(t)
	deep := filepath.Join(allowed, "site", "pages", "index.html")
	*answer = false
	if _, st := runChatTool("write_file", map[string]any{"path": deep, "content": "<h1>x</h1>"}, *env); st.OK {
		t.Fatalf("a refused write succeeded")
	}
	if _, err := os.Stat(filepath.Join(allowed, "site")); !os.IsNotExist(err) {
		t.Errorf("folders were created for a write the user refused")
	}
	*answer = true
	if _, st := runChatTool("write_file", map[string]any{"path": deep, "content": "<h1>x</h1>"}, *env); !st.OK {
		t.Fatalf("create with new folders: %+v", st)
	}
	if b, _ := os.ReadFile(deep); string(b) != "<h1>x</h1>" || len(*asked) != 2 || !(*asked)[1].New {
		t.Errorf("content %q, asked %d", b, len(*asked))
	}
	if _, st := runChatTool("write_file", map[string]any{"path": filepath.Base(allowed) + "/notes/a.txt", "content": "a"}, *env); !st.OK {
		t.Fatalf("relative: %+v", st)
	}
	if _, err := os.Stat(filepath.Join(allowed, "notes", "a.txt")); err != nil {
		t.Errorf("the relative file is not where it should be: %v", err)
	}
	os.WriteFile(filepath.Join(allowed, "sub", "notes.txt"), []byte("OLD"), 0o644)
	if _, st := runChatTool("write_file", map[string]any{"path": "notes.txt", "content": "NEW"}, *env); !st.OK {
		t.Fatalf("new file by bare name: %+v", st)
	}
	if b, _ := os.ReadFile(filepath.Join(allowed, "sub", "notes.txt")); string(b) != "OLD" {
		t.Errorf("creating notes.txt overwrote another file of that name: %q", b)
	}
	n := len(*asked)
	for _, p := range []string{filepath.Join(other, "new", "x.txt"), `..\other\new\x.txt`, filepath.Join(allowed, "..", "other", "new2", "x.txt"), `%TEMP%\x.txt`, `~\x.txt`, filepath.Join(allowed, "cfg", "new", "x.txt")} {
		if windowsOnlyPath(p) {
			continue
		}
		if _, st := runChatTool("write_file", map[string]any{"path": p, "content": "x"}, *env); st.OK {
			t.Errorf("write to %q succeeded", p)
		}
	}
	if len(*asked) != n {
		t.Errorf("the user was asked about %d writes that could never be allowed", len(*asked)-n)
	}
	if e, _ := os.ReadDir(other); len(e) != 1 {
		t.Errorf("something was created outside: %v", e)
	}
	if _, err := os.Stat(filepath.Join(allowed, "cfg", "new")); !os.IsNotExist(err) {
		t.Errorf("a folder was created inside the settings folder")
	}
}

func TestEditMatchesWindowsLineEndings(t *testing.T) {
	allowed, _, env, _, _ := toolSandbox(t)
	p := filepath.Join(allowed, "win.txt")
	os.WriteFile(p, []byte("one\r\ntwo\r\nthree\r\n"), 0o644)
	if out, st := runChatTool("edit_file", map[string]any{"path": "win.txt", "find": "one\ntwo", "replace": "1\n2"}, *env); !st.OK {
		t.Fatalf("edit: %+v %q", st, out)
	}
	if b, _ := os.ReadFile(p); string(b) != "1\r\n2\r\nthree\r\n" {
		t.Errorf("line endings were not kept: %q", b)
	}
	if out, st := runChatTool("edit_file", map[string]any{"path": "win.txt", "find": "nowhere", "replace": "x"}, *env); st.OK || !strings.Contains(out, "was not found") || !strings.Contains(out, "read_file") {
		t.Errorf("not found: %+v %q", st, out)
	}
}

func TestNoApprovalFolder(t *testing.T) {
	allowed, _, env, asked, answer := toolSandbox(t)
	second := filepath.Join(filepath.Dir(allowed), "second")
	os.MkdirAll(second, 0o755)
	env.folders = []string{allowed, second}
	env.writable = []string{allowed, second}
	env.auto = []string{second}
	*answer = false
	p := filepath.Join(second, "a.txt")
	if _, st := runChatTool("write_file", map[string]any{"path": p, "content": "one"}, *env); !st.OK || !strings.Contains(st.Info, "no approval asked") {
		t.Fatalf("auto create: %+v", st)
	}
	if _, st := runChatTool("write_file", map[string]any{"path": p, "content": "two"}, *env); !st.OK || !strings.Contains(st.Info, "previous version kept") {
		t.Fatalf("auto replace: %+v", st)
	}
	if b, _ := os.ReadFile(p); string(b) != "two" || len(*asked) != 0 {
		t.Errorf("content %q, asked %d", b, len(*asked))
	}
	if kept, _ := filepath.Glob(filepath.Join(backupDir(), "*_a.txt")); len(kept) != 1 {
		t.Errorf("the previous version was not kept: %v", kept)
	}
	if _, st := runChatTool("write_file", map[string]any{"path": filepath.Join(allowed, "b.txt"), "content": "x"}, *env); st.OK || len(*asked) != 1 {
		t.Errorf("a folder with the question on was written without asking: %+v asked=%d", st, len(*asked))
	}
	for _, bad := range []string{filepath.Join(second, "run.bat"), filepath.Join(second, "..", "other", "x.txt"), filepath.Join(filepath.Dir(second), "outside.txt")} {
		if _, st := runChatTool("write_file", map[string]any{"path": bad, "content": "x"}, *env); st.OK {
			t.Errorf("auto folder let %q through", bad)
		}
	}
}

func TestAccessSettingsNoApproval(t *testing.T) {
	allowed, _ := fileSandbox(t)
	second := filepath.Join(filepath.Dir(allowed), "second")
	os.MkdirAll(second, 0o755)
	oldRoot := root
	root = allowed
	t.Cleanup(func() { root = oldRoot })
	a, b := resolveRealpath(allowed), resolveRealpath(second)
	c := accessConfig{Enabled: true, Plypad: true, PlypadWrite: true, PlypadAuto: true, Folders: []string{b}, Writable: []string{b}, Auto: []string{b}}
	all := &chatFiles{Plypad: true, Folders: []string{b}}
	if got := chosenAuto(c, all); len(got) != 2 || !samePath(got[0], a) || !samePath(got[1], b) {
		t.Errorf("both folders without the question: %v", got)
	}
	c.Writable = nil
	if got := chosenAuto(c, all); len(got) != 1 || !samePath(got[0], a) {
		t.Errorf("a folder that is not open for changes: %v", got)
	}
	c.PlypadWrite = false
	if got := chosenAuto(c, all); len(got) != 0 {
		t.Errorf("nothing is open for changes: %v", got)
	}
	c = accessConfig{Enabled: true, Plypad: true, PlypadWrite: true, PlypadAuto: true}
	if got := chosenAuto(c, &chatFiles{Plypad: false}); len(got) != 0 {
		t.Errorf("a chat that does not use the folder: %v", got)
	}
	c.Enabled = false
	if got := chosenAuto(c, all); len(got) != 0 {
		t.Errorf("file access is off: %v", got)
	}
	if err := saveAccess(accessConfig{Enabled: true, Plypad: true, PlypadWrite: false, PlypadAuto: true, Folders: []string{b}, Writable: nil, Auto: []string{b}}); err != nil {
		t.Fatal(err)
	}
	if got := loadAccess(); got.PlypadAuto || len(got.Auto) != 0 {
		t.Errorf("no-approval without permission to change survived loading: %+v", got)
	}
}

func TestTextToolCallForms(t *testing.T) {
	for form, text := range map[string]string{
		"function tag":        `<function=read_file>{"path": "note.txt"}</function>`,
		"python tag":          `<|python_tag|>{"name": "read_file", "parameters": {"path": "note.txt"}}`,
		"tool calls marker":   `[TOOL_CALLS] [{"name": "read_file", "arguments": {"path": "note.txt"}}]`,
		"nested function":     `{"type": "function", "function": {"name": "read_file", "arguments": {"path": "note.txt"}}}`,
		"function as name":    `{"function": "read_file", "args": {"path": "note.txt"}}`,
		"tool and input":      `{"tool": "read_file", "input": {"path": "note.txt"}}`,
		"alias of the tool":   `{"name": "cat", "arguments": {"path": "note.txt"}}`,
		"arguments as string": `{"name": "read_file", "arguments": "{\"path\": \"note.txt\"}"}`,
		"in a code fence":     "```json\n{\"name\": \"read_file\", \"arguments\": {\"path\": \"note.txt\"}}\n```",
	} {
		c := parseTextToolCalls(text)
		if len(c) != 1 || c[0].Function.Name != "read_file" || c[0].Function.Arguments["path"] != "note.txt" {
			t.Errorf("%s: %v", form, c)
		}
	}
	if c := parseTextToolCalls(`<function=search_text>{"query": "x"}</function><function=list_folder>{}</function>`); len(c) != 2 || c[1].Function.Name != "list_folder" {
		t.Errorf("two calls: %v", c)
	}
	for _, text := range []string{
		`{"name": "Alice", "age": 30}`, `Here is JSON: {"name": "read_file"}`, `<function=launch_missiles>{}</function>`,
		`<function=read_file>{"path": "a"}</function> and some more words`, `[1, 2, 3]`, `{"function": {"name": "format_disk"}}`,
	} {
		if c := parseTextToolCalls(text); c != nil {
			t.Errorf("%q was taken for a tool call: %v", text, c)
		}
	}
}

func TestSystemPromptShowsWhatIsThere(t *testing.T) {
	allowed, _ := fileSandbox(t)
	p := chatToolSystemPrompt([]string{allowed}, nil, nil)
	for _, part := range []string{allowed, "note.txt", `sub\`, "search_text", "cannot change"} {
		if !strings.Contains(p, part) {
			t.Errorf("missing %q in: %s", part, p)
		}
	}
	if strings.Contains(p, "write_file") {
		t.Errorf("a read-only chat is told about writing: %s", p)
	}
	if p := chatToolSystemPrompt([]string{allowed}, []string{allowed}, []string{allowed}); !strings.Contains(p, "made at once") || strings.Contains(p, "approves or refuses") {
		t.Errorf("no-approval wording: %s", p)
	}
	if p := chatToolSystemPrompt([]string{allowed}, []string{allowed}, nil); !strings.Contains(p, "approves or refuses") {
		t.Errorf("approval wording: %s", p)
	}
}

func TestARefusalStandsForTheRestOfTheReply(t *testing.T) {
	j := &chatJob{}
	got := make(chan bool, 1)
	go func() { got <- j.askWrite(context.Background(), pendingWrite{Tool: "write_file", Path: "a.txt"}) }()
	var ch chan bool
	for i := 0; i < 200 && ch == nil; i++ {
		time.Sleep(5 * time.Millisecond)
		j.mu.Lock()
		ch = j.decide
		j.mu.Unlock()
	}
	if ch == nil {
		t.Fatal("the user was not asked")
	}
	ch <- false
	if <-got {
		t.Fatal("a refused change was allowed")
	}
	done := make(chan bool, 1)
	go func() { done <- j.askWrite(context.Background(), pendingWrite{Tool: "write_file", Path: "a.txt"}) }()
	select {
	case ok := <-done:
		j.mu.Lock()
		pending := j.pending
		j.mu.Unlock()
		if ok || pending != nil {
			t.Fatalf("asked again after a refusal: ok=%v pending=%v", ok, pending)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the user was asked again after refusing")
	}
	j2 := &chatJob{}
	go func() { got <- j2.askWrite(context.Background(), pendingWrite{}) }()
	for i := 0; i < 200; i++ {
		time.Sleep(5 * time.Millisecond)
		j2.mu.Lock()
		ch = j2.decide
		j2.mu.Unlock()
		if ch != nil {
			break
		}
	}
	ch <- true
	if !<-got || j2.denied {
		t.Fatal("an approval was treated as a refusal")
	}
}
