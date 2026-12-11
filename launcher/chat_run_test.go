// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// fakeOllama streams scripted rounds of text chunks and records the requests.
type fakeOllama struct {
	rounds [][]string
	got    []string
}

func (f *fakeOllama) start(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ps" {
			_, _ = io.WriteString(w, `{"models":[]}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.got = append(f.got, string(b))
		i := len(f.got) - 1
		if i >= len(f.rounds) {
			i = len(f.rounds) - 1
		}
		enc := json.NewEncoder(w)
		for _, c := range f.rounds[i] {
			_ = enc.Encode(map[string]any{"message": map[string]any{"role": "assistant", "content": c}, "done": false})
		}
		_ = enc.Encode(map[string]any{"message": map[string]any{"role": "assistant", "content": ""}, "done": true, "eval_count": 5, "eval_duration": 1000000})
	}))
	old := ollamaBase
	ollamaBase = srv.URL
	t.Cleanup(func() { ollamaBase = old; srv.Close() })
}

func runFake(t *testing.T, f *fakeOllama, folders []string, withTools bool) *chatJob {
	t.Helper()
	f.start(t)
	user, _ := json.Marshal(map[string]string{"role": "user", "content": "question"})
	cr := chatRun{model: "m", messages: []json.RawMessage{user}, options: map[string]any{}}
	if withTools {
		cr.tools, cr.folders = chatToolDefs(false), folders
	}
	job := &chatJob{cancel: func() {}, gpuPct: -1}
	job.run(context.Background(), cr)
	if !job.done {
		t.Fatal("the job did not finish")
	}
	if job.errMsg != "" {
		t.Fatalf("job error: %s", job.errMsg)
	}
	return job
}

func jsonPath(p string) string { return strings.ReplaceAll(p, `\`, `\\`) }

// A text tool call in <tools> tags mid-answer, with the marker split across chunks.
func TestRunTextToolCallInsideAnswer(t *testing.T) {
	allowed, _ := fileSandbox(t)
	note := jsonPath(filepath.Join(allowed, "note.txt"))
	f := &fakeOllama{rounds: [][]string{
		{"Let me look:", "\n<to", "ols>\n{\"name\": \"read_file\", \"argum", "ents\": {\"path\": \"" + note + "\"}}\n</tools>"},
		{"The code word is ZEBRA."},
	}}
	job := runFake(t, f, []string{allowed}, true)
	if got := job.content.String(); got != "Let me look:\nThe code word is ZEBRA." {
		t.Errorf("shown text = %q", got)
	}
	if len(job.steps) != 1 || !job.steps[0].OK || job.steps[0].Tool != "read_file" {
		t.Errorf("steps = %+v", job.steps)
	}
	if len(f.got) != 2 || !strings.Contains(f.got[1], "the code word is ZEBRA") || !strings.Contains(f.got[1], `"role":"tool"`) {
		t.Errorf("the file content did not go back to the model: %d requests", len(f.got))
	}
	if job.evalCount != 10 {
		t.Errorf("token count over two rounds = %d, want 10", job.evalCount)
	}
}

// The whole reply is a text tool call, then an ordinary answer.
func TestRunTextToolCallAsWholeReply(t *testing.T) {
	allowed, _ := fileSandbox(t)
	f := &fakeOllama{rounds: [][]string{
		{"{\"name\": \"list_", "folder\", \"arguments\": {\"path\": \"\"}}"},
		{"You have one folder."},
	}}
	job := runFake(t, f, []string{allowed}, true)
	if got := job.content.String(); got != "You have one folder." {
		t.Errorf("shown text = %q", got)
	}
	if len(job.steps) != 1 || job.steps[0].Tool != "list_folder" || !job.steps[0].OK {
		t.Errorf("steps = %+v", job.steps)
	}
}

// Ordinary answers, including JSON-like ones, pass through unchanged.
func TestRunOrdinaryTextIsNotSwallowed(t *testing.T) {
	allowed, _ := fileSandbox(t)
	for _, chunks := range [][]string{
		{"Hello", " there."},
		{"{\"answer\": 42}"},
		{"```python\nprint(1)\n```"},
		{"Use the <tools> menu", " in the app <", " then press OK"},
		{"Line one\n", "{not json at all"},
		{"A call to something unknown:\n{\"name\": \"delete_file\", \"arguments\": {}}"},
	} {
		f := &fakeOllama{rounds: [][]string{chunks}}
		job := runFake(t, f, []string{allowed}, true)
		if got, want := job.content.String(), strings.Join(chunks, ""); got != want {
			t.Errorf("text changed: got %q, want %q", got, want)
		}
		if len(job.steps) != 0 || len(f.got) != 1 {
			t.Errorf("%q: unexpected tool activity: steps=%+v requests=%d", chunks, job.steps, len(f.got))
		}
	}
}

// Without file access a JSON-like reply is shown as text.
func TestRunWithoutToolsRunsNothing(t *testing.T) {
	allowed, _ := fileSandbox(t)
	call := "{\"name\": \"read_file\", \"arguments\": {\"path\": \"" + jsonPath(filepath.Join(allowed, "note.txt")) + "\"}}"
	f := &fakeOllama{rounds: [][]string{{call}}}
	job := runFake(t, f, nil, false)
	if job.content.String() != call || len(job.steps) != 0 || len(f.got) != 1 {
		t.Errorf("content=%q steps=%+v requests=%d", job.content.String(), job.steps, len(f.got))
	}
	if strings.Contains(f.got[0], `"tools"`) {
		t.Error("tools were offered to the model although file access is off")
	}
}

// After the round limit the model is offered no tools.
func TestRunToolRoundLimit(t *testing.T) {
	allowed, _ := fileSandbox(t)
	f := &fakeOllama{rounds: [][]string{{"{\"name\": \"list_folder\", \"arguments\": {}}"}}}
	job := runFake(t, f, []string{allowed}, true)
	if len(job.steps) != chatToolRounds || len(f.got) != chatToolRounds+1 {
		t.Errorf("steps=%d requests=%d, want %d and %d", len(job.steps), len(f.got), chatToolRounds, chatToolRounds+1)
	}
	if strings.Contains(f.got[len(f.got)-1], `"tools"`) {
		t.Error("the last request still offered tools")
	}
}
