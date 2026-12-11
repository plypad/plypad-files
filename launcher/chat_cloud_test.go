// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testKey = "sk-test-SECRET-KEY-1234567890abcd"

// fakeProvider is a fake OpenAI-compatible server for /models and /chat/completions.
type fakeProvider struct {
	srv           *httptest.Server
	requests      []map[string]any
	auth          []string
	rounds        [][]string
	status        int
	errBody       string
	noUsageOption bool
}

func newFakeProvider(t *testing.T) *fakeProvider {
	t.Helper()
	f := &fakeProvider{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			w.WriteHeader(401)
			_, _ = io.WriteString(w, `{"error":{"message":"Incorrect API key provided"}}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = io.WriteString(w, `{"data":[{"id":"zeta-large"},{"id":"alpha-mini"}]}`)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if f.noUsageOption && body["stream_options"] != nil {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":{"message":"Unrecognized request argument: stream_options"}}`)
			return
		}
		f.requests = append(f.requests, body)
		if f.status != 0 {
			w.WriteHeader(f.status)
			_, _ = io.WriteString(w, f.errBody)
			return
		}
		if body["model"] == "no-such-model" {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"error":{"message":"The model does not exist"}}`)
			return
		}
		if body["stream"] != true {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
			return
		}
		streamed := 0
		for _, q := range f.requests {
			if q["stream"] == true {
				streamed++
			}
		}
		i := streamed - 1
		if i >= len(f.rounds) {
			i = len(f.rounds) - 1
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, d := range f.rounds[i] {
			fmt.Fprintf(w, "data: %s\n\n", d)
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func delta(content string) string {
	b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": content}}}})
	return string(b)
}

func cloudSetup(t *testing.T) {
	t.Helper()
	old := configDir
	configDir = t.TempDir()
	t.Cleanup(func() { configDir = old })
}

func cloudReq(method, path, body string, tunnel bool) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if tunnel {
		r.Header.Set("X-WebRTC-Auth", "x")
	}
	return r
}

func call(h http.HandlerFunc, r *http.Request) (int, map[string]any, string) {
	w := httptest.NewRecorder()
	h(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out, w.Body.String()
}

func addBody(base, key, model string) string {
	b, _ := json.Marshal(map[string]string{"provider": "Fake", "base_url": base, "key": key, "model": model})
	return string(b)
}

func TestCloudSettingsRules(t *testing.T) {
	cloudSetup(t)
	f := newFakeProvider(t)
	if c := loadCloud(); c.Enabled || c.Files || !c.Remote || len(c.Models) != 0 {
		t.Fatalf("default = %+v, want everything off (network use allowed once switched on)", c)
	}
	if _, out, _ := call(handleCloudAdd, cloudReq("POST", "/x", addBody(f.srv.URL, testKey, "alpha-mini"), false)); out["error"] == nil {
		t.Error("a model was added while cloud models are switched off")
	}
	if code, _, _ := call(handleChatCloud, cloudReq("POST", "/x", `{"enabled":true,"files":true,"remote":true}`, true)); code != 403 || loadCloud().Enabled {
		t.Errorf("remote switch-on: %d, enabled=%v", code, loadCloud().Enabled)
	}
	if code, _, _ := call(handleChatCloud, cloudReq("POST", "/x", `{"enabled":true,"files":true,"remote":true}`, false)); code != 200 {
		t.Fatalf("local switch-on: %d", code)
	}
	if c := loadCloud(); !c.Enabled || !c.Files || !c.Remote {
		t.Fatalf("after local switch-on: %+v", c)
	}
	for name, h := range map[string]http.HandlerFunc{"add": handleCloudAdd, "models": handleCloudModels, "remove": handleCloudRemove} {
		if code, _, _ := call(h, cloudReq("POST", "/x", addBody(f.srv.URL, testKey, "alpha-mini"), true)); code != 403 {
			t.Errorf("remote %s: got %d, want 403", name, code)
		}
	}
	if len(loadCloud().Models) != 0 || len(f.requests) != 0 {
		t.Errorf("a refused remote request reached the provider or changed the settings: %d models, %d requests", len(loadCloud().Models), len(f.requests))
	}
	_, out, _ := call(handleCloudModels, cloudReq("POST", "/x", addBody(f.srv.URL, testKey, ""), false))
	if got := fmt.Sprint(out["models"]); got != "[alpha-mini zeta-large]" {
		t.Errorf("model list = %s", got)
	}
	bad := map[string]string{
		"wrong key":       addBody(f.srv.URL, "sk-wrong-key-000000000000", "alpha-mini"),
		"unknown model":   addBody(f.srv.URL, testKey, "no-such-model"),
		"no model":        addBody(f.srv.URL, testKey, ""),
		"no key":          addBody("https://api.example.com/v1", "", "m"),
		"plain http":      addBody("http://api.example.com/v1", testKey, "m"),
		"not an address":  addBody("api.example.com", testKey, "m"),
		"address with id": addBody("https://user:pw@api.example.com/v1", testKey, "m"),
		"key with spaces": addBody(f.srv.URL, "two words", "alpha-mini"),
	}
	for name, body := range bad {
		if _, out, _ := call(handleCloudAdd, cloudReq("POST", "/x", body, false)); out["error"] == nil {
			t.Errorf("add with %s was accepted", name)
		}
	}
	if len(loadCloud().Models) != 0 {
		t.Fatalf("a refused add saved a model: %+v", loadCloud().Models)
	}
	_, out, raw := call(handleCloudAdd, cloudReq("POST", "/x", addBody(f.srv.URL+"/", testKey, "alpha-mini"), false))
	if out["error"] != nil || len(loadCloud().Models) != 1 {
		t.Fatalf("add failed: %v", out["error"])
	}
	if _, out, _ := call(handleCloudAdd, cloudReq("POST", "/x", addBody(f.srv.URL, testKey, "alpha-mini"), false)); out["error"] == nil {
		t.Error("the same model was added twice")
	}
	if strings.Contains(raw, testKey) || strings.Contains(raw, "SECRET") {
		t.Errorf("the key is in the answer to the page: %s", raw)
	}
	if !strings.Contains(raw, `"key_tail":"abcd"`) {
		t.Errorf("the page should see how the key ends: %s", raw)
	}
	file, _ := os.ReadFile(cloudFile())
	if strings.Contains(string(file), testKey) && filepath.Separator == '\\' {
		t.Errorf("on Windows the key must not be stored in the clear: %s", file)
	}
	m := loadCloud().Models[0]
	if k, err := revealSecret(m.Key); err != nil || k != testKey {
		t.Errorf("the stored key cannot be read back: %q %v", k, err)
	}
	for _, h := range []http.HandlerFunc{handleChatCloud, handleChatStatus} {
		for _, tunnel := range []bool{false, true} {
			if _, _, raw := call(h, cloudReq("GET", "/x", "", tunnel)); strings.Contains(raw, testKey) || strings.Contains(raw, m.Key) {
				t.Errorf("the key (or its stored form) is in a page answer: %s", raw)
			}
		}
	}
	if code, _, _ := call(handleChatCloud, cloudReq("POST", "/x", `{"enabled":false,"files":false,"remote":false}`, true)); code != 200 {
		t.Errorf("remote switch-off: %d", code)
	}
	if c := loadCloud(); c.Enabled || !c.Remote || len(c.Models) != 1 {
		t.Errorf("after the remote switch-off: %+v (only the main switch may change)", c)
	}
	_, _, _ = call(handleChatCloud, cloudReq("POST", "/x", `{"enabled":true,"files":false,"remote":true}`, false))
	if _, out, _ := call(handleCloudRemove, cloudReq("POST", "/x", `{"id":"`+m.ID+`"}`, false)); out["error"] != nil || len(loadCloud().Models) != 0 {
		t.Errorf("remove failed: %v", out)
	}
}

// startCloud runs one cloud reply to the end and returns the finished job.
func startCloud(t *testing.T, f *fakeProvider, folders []string, tunnel bool, files *chatFiles) (*chatJob, int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"model": cloudPrefix + loadCloud().Models[0].ID, "chat": "c1", "files": files,
		"messages": []map[string]any{{"role": "user", "content": "question"}}})
	code, out, _ := call(handleChatGenerate, cloudReq("POST", "/api/chat/generate", string(body), tunnel))
	if code != 200 {
		return nil, code, out
	}
	j := getJob(out["job"].(string))
	for {
		j.mu.Lock()
		done := j.done
		j.mu.Unlock()
		if done {
			return j, code, out
		}
	}
}

func cloudWithModel(t *testing.T, f *fakeProvider, files bool) {
	t.Helper()
	cloudSetup(t)
	_, _, _ = call(handleChatCloud, cloudReq("POST", "/x", fmt.Sprintf(`{"enabled":true,"files":%v,"remote":true}`, files), false))
	if _, out, _ := call(handleCloudAdd, cloudReq("POST", "/x", addBody(f.srv.URL, testKey, "alpha-mini"), false)); out["error"] != nil {
		t.Fatalf("add: %v", out["error"])
	}
	f.requests = nil
}

func TestCloudReplyStreams(t *testing.T) {
	f := newFakeProvider(t)
	cloudWithModel(t, f, false)
	f.rounds = [][]string{{
		`{"choices":[{"delta":{"reasoning_content":"let me think"}}]}`,
		delta("Hello"), delta(", world"),
		`{"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":7}}`,
	}}
	j, _, _ := startCloud(t, f, nil, false, nil)
	if j.errMsg != "" || j.content.String() != "Hello, world" || j.thinking.String() != "let me think" {
		t.Errorf("content=%q thinking=%q err=%q", j.content.String(), j.thinking.String(), j.errMsg)
	}
	if !j.cloud || j.evalCount != 7 || j.promptTokens != 11 {
		t.Errorf("cloud=%v tokens out=%d in=%d", j.cloud, j.evalCount, j.promptTokens)
	}
	req := f.requests[0]
	if req["model"] != "alpha-mini" || req["tools"] != nil {
		t.Errorf("request model=%v tools=%v (no file access was allowed)", req["model"], req["tools"])
	}
	if f.auth[len(f.auth)-1] != "Bearer "+testKey {
		t.Error("the provider did not get the key")
	}
}

func TestCloudReplyWithoutStreamOptions(t *testing.T) {
	f := newFakeProvider(t)
	cloudWithModel(t, f, false)
	f.noUsageOption = true
	f.rounds = [][]string{{delta("fine")}}
	if j, _, _ := startCloud(t, f, nil, false, nil); j.errMsg != "" || j.content.String() != "fine" {
		t.Errorf("a server without stream_options: content=%q err=%q", j.content.String(), j.errMsg)
	}
}

func TestCloudToolsStayInsideTheGuard(t *testing.T) {
	allowed, other := fileSandbox(t)
	oldRoot := root
	root = allowed
	t.Cleanup(func() { root = oldRoot })
	f := newFakeProvider(t)
	keep := configDir
	_ = keep
	_, _, _ = call(handleChatCloud, cloudReq("POST", "/x", `{"enabled":true,"files":true,"remote":true}`, false))
	if _, out, _ := call(handleCloudAdd, cloudReq("POST", "/x", addBody(f.srv.URL, testKey, "alpha-mini"), false)); out["error"] != nil {
		t.Fatalf("add: %v", out["error"])
	}
	f.requests = nil
	js := func(p string) string { return strings.ReplaceAll(strings.ReplaceAll(p, `\`, `\\`), `"`, `\"`) }
	toolCall := func(id, name, args string) string {
		half := len(args) / 2
		a, _ := json.Marshal(args[:half])
		b, _ := json.Marshal(args[half:])
		return `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"` + id + `","function":{"name":"` + name + `","arguments":` + string(a) + `}}]}}]}` + "\x00" +
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":` + string(b) + `}}]}}]}`
	}
	split := func(s string) []string { return strings.Split(s, "\x00") }
	f.rounds = [][]string{
		split(toolCall("call_a", "read_file", `{"path":"`+js(filepath.Join(allowed, "note.txt"))+`"}`)),
		split(toolCall("call_b", "read_file", `{"path":"`+js(filepath.Join(other, "secret.txt"))+`"}`)),
		split(toolCall("call_c", "read_file", `{"path":"`+js(filepath.Join(allowed, "cfg", "chat_cloud.json"))+`"}`)),
		{delta("The word is ZEBRA.")},
	}
	j, code, out := startCloud(t, f, []string{allowed}, false, nil)
	if j == nil {
		t.Fatalf("generate: %d %v", code, out)
	}
	if j.errMsg != "" || j.content.String() != "The word is ZEBRA." || len(j.steps) != 3 {
		t.Fatalf("content=%q steps=%+v err=%q", j.content.String(), j.steps, j.errMsg)
	}
	if !j.steps[0].OK || j.steps[1].OK || j.steps[2].OK {
		t.Errorf("steps: allowed file must be read, the outside file and the settings file refused: %+v", j.steps)
	}
	all, _ := json.Marshal(f.requests)
	sent := string(all)
	if !strings.Contains(sent, "the code word is ZEBRA") {
		t.Error("the allowed file's content did not reach the model")
	}
	for _, secret := range []string{outsideSecret, "KEY-MATERIAL", testKey} {
		if strings.Contains(sent, secret) {
			t.Errorf("%q was sent to the provider", secret)
		}
	}
	if !strings.Contains(sent, `"tool_call_id":"call_a"`) || f.requests[0]["tools"] == nil {
		t.Error("tool results must go back under the provider's call ids, and tools must be offered")
	}
	_, _, _ = call(handleChatCloud, cloudReq("POST", "/x", `{"enabled":true,"files":false,"remote":true}`, false))
	f.requests = nil
	f.rounds = [][]string{{delta("no files")}}
	if j, _, _ := startCloud(t, f, []string{allowed}, false, nil); j.content.String() != "no files" || len(j.steps) != 0 || f.requests[0]["tools"] != nil {
		t.Errorf("with file access off for cloud models tools were still offered: %v", f.requests[0]["tools"])
	}
}

func TestCloudUseOverTheNetwork(t *testing.T) {
	f := newFakeProvider(t)
	cloudWithModel(t, f, false)
	f.rounds = [][]string{{delta("hi")}}
	if j, _, _ := startCloud(t, f, nil, true, nil); j == nil || j.content.String() != "hi" {
		t.Error("with network use allowed a remote request must work")
	}
	_, _, _ = call(handleChatCloud, cloudReq("POST", "/x", `{"enabled":true,"files":false,"remote":false}`, false))
	n := len(f.requests)
	if j, code, _ := startCloud(t, f, nil, true, nil); j != nil || code != 403 || len(f.requests) != n {
		t.Errorf("with network use off a remote request got %d and %d provider calls", code, len(f.requests)-n)
	}
	offered := func(tunnel bool) bool {
		_, out, _ := call(handleChatStatus, cloudReq("GET", "/x", "", tunnel))
		list, _ := out["models"].([]any)
		for _, m := range list {
			if mm, _ := m.(map[string]any); mm != nil && mm["cloud"] == true {
				return true
			}
		}
		return false
	}
	if offered(true) {
		t.Error("a cloud model is offered to a remote page although network use is off")
	}
	if !offered(false) {
		t.Error("on the PC itself the cloud model must still be offered")
	}
	if j, _, _ := startCloud(t, f, nil, false, nil); j == nil {
		t.Error("on the PC itself it must keep working")
	}
	_, _, _ = call(handleChatCloud, cloudReq("POST", "/x", `{"enabled":false,"files":false,"remote":true}`, false))
	n = len(f.requests)
	if j, code, _ := startCloud(t, f, nil, false, nil); j != nil || code != 403 || len(f.requests) != n {
		t.Errorf("block off: got %d", code)
	}
}

func TestCloudErrorsAreExplained(t *testing.T) {
	f := newFakeProvider(t)
	cloudWithModel(t, f, false)
	for status, want := range map[int]string{401: "did not accept the API key", 429: "out of credit or over its limit", 404: "has no model called", 503: "having trouble"} {
		f.status, f.errBody = status, `{"error":{"message":"provider detail `+fmt.Sprint(status)+`"}}`
		j, _, _ := startCloud(t, f, nil, false, nil)
		if !strings.Contains(j.errMsg, want) || !strings.Contains(j.errMsg, "provider detail") || strings.Contains(j.errMsg, testKey) {
			t.Errorf("status %d -> %q", status, j.errMsg)
		}
	}
	f.status = 0
	f.rounds = [][]string{{delta("partial"), `{"error":{"message":"overloaded"}}`}}
	if j, _, _ := startCloud(t, f, nil, false, nil); !strings.Contains(j.errMsg, "overloaded") {
		t.Errorf("an error in the middle of the stream: %q", j.errMsg)
	}
	if got := cloudErrorText(500, []byte("<html>gateway</html>"), "m"); strings.Contains(got, "<html>") {
		t.Errorf("a non-JSON error page leaked into the message: %q", got)
	}
}

func TestCloudStop(t *testing.T) {
	f := newFakeProvider(t)
	cloudWithModel(t, f, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	j := &chatJob{cancel: func() {}, cloud: true}
	user, _ := json.Marshal(map[string]string{"role": "user", "content": "q"})
	key, _ := revealSecret(loadCloud().Models[0].Key)
	j.runCloud(ctx, chatRun{messages: []json.RawMessage{user}}, loadCloud().Models[0], key)
	if !j.done || j.errMsg != "" {
		t.Errorf("a stopped cloud reply: done=%v err=%q (stopping is not an error)", j.done, j.errMsg)
	}
}

func TestCleanBaseURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.openai.com/v1/":    "https://api.openai.com/v1",
		" https://openrouter.ai/api/v1": "https://openrouter.ai/api/v1",
		"http://localhost:1234/v1":      "http://localhost:1234/v1",
		"http://127.0.0.1:1234/v1":      "http://127.0.0.1:1234/v1",
	} {
		if got, err := cleanBaseURL(in); err != nil || got != want {
			t.Errorf("cleanBaseURL(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "api.openai.com/v1", "http://api.openai.com/v1", "ftp://x/v1", "https://u:p@x/v1", "https://x/v1?key=1", "http://192.168.1.5:8080/v1", "file:///c:/x"} {
		if got, err := cleanBaseURL(in); err == nil {
			t.Errorf("cleanBaseURL(%q) accepted as %q", in, got)
		}
	}
}

func TestToProviderMessages(t *testing.T) {
	plain, _ := json.Marshal(map[string]any{"role": "user", "content": "hi"})
	img, _ := json.Marshal(map[string]any{"role": "user", "content": "what is this", "images": []string{"QUJD"}})
	out, _ := json.Marshal(toProviderMessages([]json.RawMessage{plain, img}))
	s := string(out)
	if !strings.Contains(s, `{"content":"hi","role":"user"}`) && !strings.Contains(s, `{"role":"user","content":"hi"}`) {
		t.Errorf("a plain message was changed: %s", s)
	}
	if !strings.Contains(s, `"type":"image_url"`) || !strings.Contains(s, "data:image/jpeg;base64,QUJD") || !strings.Contains(s, `"text":"what is this"`) {
		t.Errorf("an image was not converted: %s", s)
	}
}
