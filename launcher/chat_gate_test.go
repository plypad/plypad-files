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
	"strings"
	"testing"
)

// gateRun runs one reply against a stand-in Ollama and records gate and reply requests.
func gateRun(t *testing.T, verdict string, msgs ...[2]string) (gate []string, replies []string, job *chatJob) {
	t.Helper()
	allowed, _ := fileSandbox(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path != "/api/chat":
			_, _ = io.WriteString(w, `{"models":[]}`)
		case strings.Contains(string(b), `"stream":false`):
			gate = append(gate, string(b))
			if verdict == "fail" {
				w.WriteHeader(500)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"message": map[string]any{"role": "assistant", "content": verdict}, "done": true})
		default:
			replies = append(replies, string(b))
			enc := json.NewEncoder(w)
			_ = enc.Encode(map[string]any{"message": map[string]any{"role": "assistant", "content": "an answer"}, "done": false})
			_ = enc.Encode(map[string]any{"message": map[string]any{"role": "assistant", "content": ""}, "done": true, "eval_count": 5, "eval_duration": 1000000})
		}
	}))
	old := ollamaBase
	ollamaBase = srv.URL
	t.Cleanup(func() { ollamaBase = old; srv.Close() })
	var raw []json.RawMessage
	for _, m := range msgs {
		b, _ := json.Marshal(map[string]string{"role": m[0], "content": m[1]})
		raw = append(raw, b)
	}
	cr := chatRun{model: "m", messages: raw, options: map[string]any{"num_ctx": 8192}, gate: true,
		tools: chatToolDefs(true), folders: []string{allowed}, writable: []string{allowed}}
	job = &chatJob{cancel: func() {}, gpuPct: -1}
	job.run(context.Background(), cr)
	if !job.done || job.errMsg != "" {
		t.Fatalf("job done=%v error=%q", job.done, job.errMsg)
	}
	return gate, replies, job
}

func TestGateOrdinaryQuestionGetsNoTools(t *testing.T) {
	gate, replies, job := gateRun(t, `{"files": false}`, [2]string{"user", "what model are you?"})
	if len(gate) != 1 || len(replies) != 1 {
		t.Fatalf("gate %d replies %d", len(gate), len(replies))
	}
	if strings.Contains(replies[0], `"tools"`) || strings.Contains(replies[0], `"role":"system"`) || strings.Contains(replies[0], "list_folder") {
		t.Errorf("an ordinary question went out with the file tools: %s", replies[0])
	}
	if !strings.Contains(replies[0], "what model are you?") || job.content.String() != "an answer" {
		t.Errorf("reply request %s, shown %q", replies[0], job.content.String())
	}
	var q struct {
		Format   map[string]any `json:"format"`
		Options  map[string]any `json:"options"`
		Messages []struct{ Role, Content string }
	}
	if json.Unmarshal([]byte(gate[0]), &q) != nil || q.Format == nil || q.Options["num_ctx"].(float64) != 8192 || len(q.Messages) != 2 {
		t.Fatalf("gate request: %s", gate[0])
	}
	if !strings.Contains(q.Messages[0].Content, "note.txt") || !strings.Contains(q.Messages[1].Content, "LAST message of the user:\nwhat model are you?") {
		t.Errorf("gate messages: %+v", q.Messages)
	}
}

func TestGateFileQuestionGetsTools(t *testing.T) {
	_, replies, _ := gateRun(t, `{"files": true}`, [2]string{"user", "read note.txt"})
	if len(replies) != 1 || !strings.Contains(replies[0], `"tools"`) || !strings.Contains(replies[0], `"role":"system"`) || !strings.Contains(replies[0], "write_file") {
		t.Errorf("a file question went out without the tools: %v", replies)
	}
}

// An unusable verdict keeps the tools.
func TestGateFailureKeepsTools(t *testing.T) {
	for _, v := range []string{"fail", "", "maybe", `{"other": 1}`, `{"files": "yes"}`} {
		gate, replies, _ := gateRun(t, v, [2]string{"user", "hello"})
		if len(gate) != 1 || len(replies) != 1 || !strings.Contains(replies[0], `"tools"`) || !strings.Contains(replies[0], `"role":"system"`) {
			t.Errorf("verdict %q: gate %d, reply %v", v, len(gate), replies)
		}
	}
}

func TestGateTranscript(t *testing.T) {
	gate, _, _ := gateRun(t, `{"files": true}`,
		[2]string{"user", "open the report"}, [2]string{"assistant", "It says 42."}, [2]string{"user", strings.Repeat("λ", 900)})
	var q struct {
		Messages []struct{ Role, Content string }
	}
	_ = json.Unmarshal([]byte(gate[0]), &q)
	talk := q.Messages[1].Content
	if !strings.Contains(talk, "User earlier: open the report") || !strings.Contains(talk, "Assistant earlier: It says 42.") ||
		!strings.Contains(talk, "LAST message of the user:\n"+strings.Repeat("λ", 700)+" ...") || strings.Contains(talk, strings.Repeat("λ", 701)) {
		t.Errorf("transcript: %q", talk[:200])
	}
	gate, replies, _ := gateRun(t, `{"files": false}`, [2]string{"assistant", "hi"})
	if len(gate) != 0 || !strings.Contains(replies[0], `"tools"`) {
		t.Errorf("no user message: gate %d", len(gate))
	}
}

// A chat without folders sends no gate request.
func TestNoGateWithoutFolders(t *testing.T) {
	f := &fakeOllama{rounds: [][]string{{"hello"}}}
	runFake(t, f, nil, false)
	if len(f.got) != 1 || strings.Contains(f.got[0], `"format"`) {
		t.Errorf("requests: %v", f.got)
	}
}
