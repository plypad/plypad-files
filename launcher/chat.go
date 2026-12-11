// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

// Chat tab: saved chats and model replies generated as polled jobs.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ollamaBase is the Ollama API address.
var ollamaBase = "http://127.0.0.1:11434"

const (
	chatMaxBody    = 64 << 20
	chatPollWait   = 900 * time.Millisecond
	chatJobKeep    = 10 * time.Minute
	chatDefaultCtx = 8192
)

// chatRoute registers a chat handler that drains the request body after it returns.
func chatRoute(mux *http.ServeMux, path string, h http.HandlerFunc) {
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		defer func() { _, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20)) }()
		h(w, r)
	})
}

func registerChatRoutes(mux *http.ServeMux) {
	chatRoute(mux, "/api/chat/status", handleChatStatus)
	chatRoute(mux, "/api/chat/list", handleChatList)
	chatRoute(mux, "/api/chat/sync", handleChatSync)
	chatRoute(mux, "/api/chat/get", handleChatGet)
	chatRoute(mux, "/api/chat/save", withParts(handleChatSave))
	chatRoute(mux, "/api/chat/rename", handleChatRename)
	chatRoute(mux, "/api/chat/delete", handleChatDelete)
	chatRoute(mux, "/api/chat/generate", withParts(handleChatGenerate))
	chatRoute(mux, "/api/chat/part", handleChatPart)
	chatRoute(mux, "/api/chat/poll", handleChatPoll)
	chatRoute(mux, "/api/chat/stop", handleChatStop)
	chatRoute(mux, "/api/chat/warm", handleChatWarm)
	registerChatFileRoutes(mux)
	registerChatCloudRoutes(mux)
	registerChatSetupRoutes(mux)
}

func ollamaUp() bool {
	resp, err := (&http.Client{Timeout: 1500 * time.Millisecond}).Get(ollamaBase + "/api/version")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == 200
}

// findOllama returns the path of the Ollama executable, or "".
func findOllama() string {
	if p, err := exec.LookPath(ollamaExe); err == nil {
		return p
	}
	var dirs []string
	dirs = append(dirs, filepath.SplitList(userEnvVar("Path"))...)
	if la := os.Getenv("LOCALAPPDATA"); la != "" {
		dirs = append(dirs, filepath.Join(la, "Programs", "Ollama"))
	}
	dirs = append(dirs, "/usr/local/bin", "/usr/bin", "/opt/homebrew/bin")
	for _, d := range dirs {
		d = strings.Trim(strings.TrimSpace(d), `"`)
		if d == "" {
			continue
		}
		p := filepath.Join(d, ollamaExe)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

var ollamaStartMu sync.Mutex

// ensureOllama starts "ollama serve" hidden when Ollama is installed but not running.
func ensureOllama() (up, installed bool) {
	if ollamaUp() {
		return true, true
	}
	ollamaStartMu.Lock()
	defer ollamaStartMu.Unlock()
	if ollamaUp() {
		return true, true
	}
	exe := findOllama()
	if exe == "" {
		return false, false
	}
	cmd := exec.Command(exe, "serve")
	cmd.SysProcAttr = hiddenProcAttr()
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(kv), "OLLAMA_MODELS=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	if v := strings.TrimSpace(userEnvVar("OLLAMA_MODELS")); v != "" {
		cmd.Env = append(cmd.Env, "OLLAMA_MODELS="+v)
	}
	if cmd.Start() != nil {
		return false, true
	}
	go func() { _ = cmd.Wait() }()
	for i := 0; i < 24; i++ {
		time.Sleep(500 * time.Millisecond)
		if ollamaUp() {
			return true, true
		}
	}
	return false, true
}

var (
	capsMu    sync.Mutex
	capsCache = map[string][]string{}
)

// modelCaps returns Ollama's capability list for a model ("thinking", "vision", ...).
func modelCaps(name string) []string {
	capsMu.Lock()
	if c, ok := capsCache[name]; ok {
		capsMu.Unlock()
		return c
	}
	capsMu.Unlock()

	body, _ := json.Marshal(map[string]string{"model": name})
	resp, err := (&http.Client{Timeout: 8 * time.Second}).Post(ollamaBase+"/api/show", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var out struct {
		Capabilities []string `json:"capabilities"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&out) != nil {
		return nil
	}
	capsMu.Lock()
	capsCache[name] = out.Capabilities
	capsMu.Unlock()
	return out.Capabilities
}

func hasCap(caps []string, want string) bool {
	for _, c := range caps {
		if c == want {
			return true
		}
	}
	return false
}

// GET /api/chat/status -> {ollama, installed, models:[{name, think, vision}]}
func handleChatStatus(w http.ResponseWriter, r *http.Request) {
	up, installed := ensureOllama()
	if up && healModelsDir() {
		up = ollamaUp()
	}
	type model struct {
		Name   string `json:"name"`
		Label  string `json:"label,omitempty"`
		Think  bool   `json:"think"`
		Vision bool   `json:"vision"`
		Tools  bool   `json:"tools"`
		Cloud  bool   `json:"cloud"`
	}
	models := []model{}
	if up {
		resp, err := (&http.Client{Timeout: 8 * time.Second}).Get(ollamaBase + "/api/tags")
		if err == nil {
			var tags struct {
				Models []struct {
					Name string `json:"name"`
				} `json:"models"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&tags)
			resp.Body.Close()
			for _, m := range tags.Models {
				caps := modelCaps(m.Name)
				models = append(models, model{Name: m.Name, Think: hasCap(caps, "thinking"), Vision: hasCap(caps, "vision"), Tools: hasCap(caps, "tools")})
			}
			sort.Slice(models, func(i, j int) bool { return models[i].Name < models[j].Name })
		}
	}
	if cc := loadCloud(); cc.Enabled && (cc.Remote || !isTunnelRequest(r)) {
		for _, m := range cc.Models {
			models = append(models, model{Name: cloudPrefix + m.ID, Label: m.label(), Tools: cc.Files, Cloud: true})
		}
	}
	writeJSON(w, 200, map[string]any{"ollama": up, "installed": installed, "models": models, "gpu": sysVRAM() > 0, "cloud": cloudPublic(r)})
}

// chatsDir holds one JSON file per saved chat.
func chatsDir() string {
	d := configDir
	if d == "" {
		d = os.TempDir()
	}
	return filepath.Join(d, "chats")
}

func chatFile(id string) (string, bool) {
	if !validUID(id) || strings.Contains(id, "..") {
		return "", false
	}
	return filepath.Join(chatsDir(), id+".json"), true
}

type chatHead struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Updated int64  `json:"updated"`
}

type headCacheEntry struct {
	mod  time.Time
	size int64
	head chatHead
}

var (
	headMu    sync.Mutex
	headCache = map[string]headCacheEntry{}
)

// chatHeads lists the saved chats, newest first, re-reading only changed files.
func chatHeads() []chatHead {
	heads := []chatHead{}
	entries, _ := os.ReadDir(chatsDir())
	seen := map[string]bool{}
	headMu.Lock()
	defer headMu.Unlock()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		seen[e.Name()] = true
		if c, ok := headCache[e.Name()]; ok && c.mod.Equal(info.ModTime()) && c.size == info.Size() {
			heads = append(heads, c.head)
			continue
		}
		b, err := os.ReadFile(filepath.Join(chatsDir(), e.Name()))
		if err != nil {
			continue
		}
		var h chatHead
		if json.Unmarshal(b, &h) != nil || h.ID == "" {
			continue
		}
		headCache[e.Name()] = headCacheEntry{info.ModTime(), info.Size(), h}
		heads = append(heads, h)
	}
	for name := range headCache {
		if !seen[name] {
			delete(headCache, name)
		}
	}
	sort.Slice(heads, func(i, j int) bool { return heads[i].Updated > heads[j].Updated })
	return heads
}

func handleChatList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, chatHeads())
}

// GET /api/chat/sync: saved chats, chats with a reply in progress, access and cloud settings.
func handleChatSync(w http.ResponseWriter, r *http.Request) {
	live := []string{}
	jobsMu.Lock()
	for _, j := range jobs {
		j.mu.Lock()
		if !j.done && j.chat != "" {
			live = append(live, j.chat)
		}
		j.mu.Unlock()
	}
	jobsMu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"chats": chatHeads(), "live": live, "access": accessPayload(loadAccess(), r), "cloud": cloudPublic(r)})
}

func handleChatGet(w http.ResponseWriter, r *http.Request) {
	p, ok := chatFile(r.URL.Query().Get("id"))
	if !ok {
		http.Error(w, "bad id", 400)
		return
	}
	b, err := os.ReadFile(p)
	if err != nil {
		http.Error(w, "not found", 404)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

func writeChatFile(p string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// chatDoc is the part of a chat file needed to merge two versions of it.
type chatDoc struct {
	ID         string            `json:"id"`
	Title      string            `json:"title"`
	Updated    int64             `json:"updated"`
	RootActive int               `json:"rootActive"`
	Files      json.RawMessage   `json:"files,omitempty"`
	Nodes      []json.RawMessage `json:"nodes"`
}

func nodeID(raw json.RawMessage) string {
	var n struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &n)
	return n.ID
}

var chatSaveMu sync.Mutex

// POST /api/chat/save: stores a chat, keeping saved nodes missing from the incoming copy.
func handleChatSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, chatMaxBody))
	if err != nil {
		http.Error(w, "too large", 413)
		return
	}
	var in chatDoc
	if json.Unmarshal(b, &in) != nil {
		http.Error(w, "bad json", 400)
		return
	}
	p, ok := chatFile(in.ID)
	if !ok {
		http.Error(w, "bad id", 400)
		return
	}
	chatSaveMu.Lock()
	defer chatSaveMu.Unlock()

	merged := false
	if old, err := os.ReadFile(p); err == nil {
		var disk chatDoc
		if json.Unmarshal(old, &disk) == nil {
			have := make(map[string]bool, len(in.Nodes))
			for _, n := range in.Nodes {
				have[nodeID(n)] = true
			}
			for _, n := range disk.Nodes {
				if id := nodeID(n); id != "" && !have[id] {
					in.Nodes = append(in.Nodes, n)
					merged = true
				}
			}
		}
	}
	in.Updated = time.Now().UnixMilli()
	out, _ := json.Marshal(in)
	if err := writeChatFile(p, out); err != nil {
		http.Error(w, "write failed", 500)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "updated": in.Updated, "merged": merged})
}

func handleChatRename(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	var in struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in) != nil || strings.TrimSpace(in.Title) == "" {
		http.Error(w, "bad request", 400)
		return
	}
	p, ok := chatFile(in.ID)
	if !ok {
		http.Error(w, "bad id", 400)
		return
	}
	b, err := os.ReadFile(p)
	if err != nil {
		http.Error(w, "not found", 404)
		return
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(b, &doc) != nil {
		http.Error(w, "damaged chat", 500)
		return
	}
	doc["title"], _ = json.Marshal(strings.TrimSpace(in.Title))
	doc["updated"], _ = json.Marshal(time.Now().UnixMilli())
	out, _ := json.Marshal(doc)
	if writeChatFile(p, out) != nil {
		http.Error(w, "write failed", 500)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func handleChatDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	var in struct {
		ID string `json:"id"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in) != nil {
		http.Error(w, "bad request", 400)
		return
	}
	p, ok := chatFile(in.ID)
	if !ok {
		http.Error(w, "bad id", 400)
		return
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		http.Error(w, "delete failed", 500)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

type chatJob struct {
	mu           sync.Mutex
	content      strings.Builder
	thinking     strings.Builder
	done         bool
	stopped      bool
	errMsg       string
	evalCount    int64
	evalDurNs    int64
	thinkStart   time.Time
	thinkEnd     time.Time
	finished     time.Time
	cancel       context.CancelFunc
	model        string
	chat         string
	steps        []toolStep
	cloud        bool
	promptTokens int64
	pending      *pendingWrite
	decide       chan bool
	denied       bool
	gpuPct       int
	checking     bool
}

var (
	jobsMu sync.Mutex
	jobs   = map[string]*chatJob{}
)

func getJob(id string) *chatJob {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	return jobs[id]
}

func sweepJobs() {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	for id, j := range jobs {
		j.mu.Lock()
		old := j.done && time.Since(j.finished) > chatJobKeep
		j.mu.Unlock()
		if old {
			delete(jobs, id)
		}
	}
}

// POST /api/chat/generate {model, messages, think?, num_ctx?} -> {job}
func handleChatGenerate(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	var in struct {
		Model    string          `json:"model"`
		Messages json.RawMessage `json:"messages"`
		Think    *bool           `json:"think"`
		NumCtx   int             `json:"num_ctx"`
		CPUOnly  bool            `json:"cpu_only"`
		Chat     string          `json:"chat"`
		Files    *chatFiles      `json:"files"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, chatMaxBody)).Decode(&in) != nil || in.Model == "" || len(in.Messages) == 0 {
		http.Error(w, "bad request", 400)
		return
	}
	var msgs []json.RawMessage
	if json.Unmarshal(in.Messages, &msgs) != nil || len(msgs) == 0 {
		http.Error(w, "bad request", 400)
		return
	}
	if isCloudRef(in.Model) {
		startCloudReply(w, r, in.Model, msgs, in.Chat, in.Files)
		return
	}
	up, installed := ensureOllama()
	if up && healModelsDir() {
		up = ollamaUp()
	}
	if !up {
		msg := "Ollama is not running on this PC."
		if !installed {
			msg = "Ollama is not installed on this PC."
		}
		writeJSON(w, 503, map[string]any{"error": msg})
		return
	}
	if msg := tooLargeMsg(in.Model); msg != "" {
		writeJSON(w, 400, map[string]any{"error": msg})
		return
	}
	options := localOptions(in.Model, in.NumCtx, in.CPUOnly)
	loading := loadedGPUPercent(in.Model) < 0
	cr := chatRun{model: in.Model, messages: msgs, think: in.Think, options: options}
	ac := loadAccess()
	if folders := chosenFolders(ac, in.Files); len(folders) > 0 && hasCap(modelCaps(in.Model), "tools") {
		cr.folders = folders
		cr.writable = chosenWritable(ac, in.Files)
		cr.auto = chosenAuto(ac, in.Files)
		cr.tools = chatToolDefs(len(cr.writable) > 0)
		cr.gate = true
	}

	sweepJobs()
	ctx, cancel := context.WithCancel(context.Background())
	job := &chatJob{cancel: cancel, model: in.Model, gpuPct: -1, chat: in.Chat}
	id := randHex(8)
	jobsMu.Lock()
	jobs[id] = job
	jobsMu.Unlock()
	go job.run(ctx, cr)
	writeJSON(w, 200, map[string]any{"job": id, "loading": loading})
}

// localOptions returns the Ollama options for a local model.
func localOptions(model string, numCtx int, cpuOnly bool) map[string]any {
	if numCtx <= 0 {
		numCtx = chatDefaultCtx
	}
	options := map[string]any{"num_ctx": numCtx}
	if cpuOnly {
		options["num_gpu"] = 0
		markForcedCPU(model, true)
	} else if wasForced, firstAuto := markForcedCPU(model, false), firstAutoUse(model); wasForced || firstAuto {
		if sysVRAM() > 0 && loadedGPUPercent(model) == 0 {
			unloadModel(model)
		}
	}
	return options
}

var (
	warmMu  sync.Mutex
	warming = map[string]bool{}
)

// replyRunning reports whether any reply is being generated.
func replyRunning() bool {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	for _, j := range jobs {
		j.mu.Lock()
		done := j.done
		j.mu.Unlock()
		if !done {
			return true
		}
	}
	return false
}

// POST /api/chat/warm {model, cpu_only} -> {loaded, loading}
func handleChatWarm(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	var in struct {
		Model   string `json:"model"`
		CPUOnly bool   `json:"cpu_only"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil || in.Model == "" {
		http.Error(w, "bad request", 400)
		return
	}
	if isCloudRef(in.Model) || replyRunning() || !ollamaUp() {
		writeJSON(w, 200, map[string]any{"loaded": false, "loading": false})
		return
	}
	if loadedGPUPercent(in.Model) >= 0 {
		writeJSON(w, 200, map[string]any{"loaded": true, "loading": false})
		return
	}
	if tooLargeMsg(in.Model) != "" {
		writeJSON(w, 200, map[string]any{"loaded": false, "loading": false})
		return
	}
	warmMu.Lock()
	busy := warming[in.Model]
	warming[in.Model] = true
	warmMu.Unlock()
	if !busy {
		options := localOptions(in.Model, 0, in.CPUOnly)
		go func() {
			defer func() { warmMu.Lock(); delete(warming, in.Model); warmMu.Unlock() }()
			body, _ := json.Marshal(map[string]any{"model": in.Model, "options": options})
			resp, err := (&http.Client{Timeout: 5 * time.Minute}).Post(ollamaBase+"/api/generate", "application/json", bytes.NewReader(body))
			if err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}()
	}
	writeJSON(w, 200, map[string]any{"loaded": false, "loading": true})
}

func (j *chatJob) finish(errMsg string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.done {
		return
	}
	j.done = true
	j.finished = time.Now()
	if !j.thinkStart.IsZero() && j.thinkEnd.IsZero() {
		j.thinkEnd = j.finished
	}
	if !j.stopped {
		j.errMsg = errMsg
	}
}

// chatRun holds the inputs of one reply.
type chatRun struct {
	model    string
	messages []json.RawMessage
	think    *bool
	options  map[string]any
	tools    []map[string]any
	folders  []string
	writable []string
	auto     []string
	gate     bool
}

type toolCall struct {
	ID       string `json:"id,omitempty"`
	Function struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	} `json:"function"`
}

// run produces one reply, executing tool calls between rounds.
func (j *chatJob) run(ctx context.Context, cr chatRun) {
	defer j.cancel()
	if cr.gate {
		j.mu.Lock()
		j.checking = true
		j.mu.Unlock()
		need := needsFiles(ctx, cr)
		j.mu.Lock()
		j.checking = false
		j.mu.Unlock()
		if need {
			sys, _ := json.Marshal(map[string]string{"role": "system", "content": chatToolSystemPrompt(cr.folders, cr.writable, cr.auto)})
			cr.messages = append([]json.RawMessage{sys}, cr.messages...)
		} else {
			cr.tools, cr.folders, cr.writable, cr.auto = nil, nil, nil, nil
		}
	}
	for round := 0; ; round++ {
		req := map[string]any{"model": cr.model, "messages": cr.messages, "stream": true, "options": cr.options}
		if cr.think != nil {
			req["think"] = *cr.think
		}
		if len(cr.tools) > 0 && round < chatToolRounds {
			req["tools"] = cr.tools
		}
		body, _ := json.Marshal(req)
		calls, content, ok := j.streamOnce(ctx, body, req["tools"] != nil)
		if !ok {
			return
		}
		if len(calls) == 0 {
			pct := loadedGPUPercent(cr.model)
			j.mu.Lock()
			j.gpuPct = pct
			j.mu.Unlock()
			j.finish("")
			return
		}
		am, _ := json.Marshal(map[string]any{"role": "assistant", "content": content, "tool_calls": calls})
		cr.messages = append(cr.messages, am)
		for _, c := range calls {
			env := toolEnv{folders: cr.folders, writable: cr.writable, auto: cr.auto, confirm: func(p pendingWrite) bool { return j.askWrite(ctx, p) }}
			out, step := runChatTool(c.Function.Name, c.Function.Arguments, env)
			j.mu.Lock()
			j.steps = append(j.steps, step)
			j.mu.Unlock()
			tm, _ := json.Marshal(map[string]any{"role": "tool", "content": out, "tool_name": c.Function.Name})
			cr.messages = append(cr.messages, tm)
		}
	}
}

// streamOnce sends one request to Ollama and streams the reply into the job.
func (j *chatJob) streamOnce(ctx context.Context, body []byte, tools bool) (calls []toolCall, content string, ok bool) {
	req, err := http.NewRequestWithContext(ctx, "POST", ollamaBase+"/api/chat", bytes.NewReader(body))
	if err != nil {
		j.finish(err.Error())
		return nil, "", false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			j.finish("")
		} else {
			j.finish("Cannot reach Ollama: " + err.Error())
		}
		return nil, "", false
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			j.finish(runErrorText(j.model, e.Error))
		} else {
			j.finish("Ollama returned HTTP " + strconv.Itoa(resp.StatusCode))
		}
		return nil, "", false
	}

	rd := bufio.NewReaderSize(resp.Body, 64<<10)
	var text, held, tail strings.Builder
	holding, heldForGood := tools, false
	emit := func(s string) {
		if s == "" {
			return
		}
		if !j.thinkStart.IsZero() && j.thinkEnd.IsZero() {
			j.thinkEnd = time.Now()
		}
		j.content.WriteString(s)
	}
	for {
		line, err := rd.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var chunk struct {
				Message struct {
					Content   string     `json:"content"`
					Thinking  string     `json:"thinking"`
					ToolCalls []toolCall `json:"tool_calls"`
				} `json:"message"`
				Done         bool   `json:"done"`
				Error        string `json:"error"`
				EvalCount    int64  `json:"eval_count"`
				EvalDuration int64  `json:"eval_duration"`
			}
			if json.Unmarshal(line, &chunk) == nil {
				if chunk.Error != "" {
					j.finish(runErrorText(j.model, chunk.Error))
					return nil, "", false
				}
				calls = append(calls, chunk.Message.ToolCalls...)
				text.WriteString(chunk.Message.Content)
				j.mu.Lock()
				if chunk.Message.Thinking != "" {
					if j.thinkStart.IsZero() {
						j.thinkStart = time.Now()
					}
					j.thinking.WriteString(chunk.Message.Thinking)
				}
				if chunk.Message.Content != "" {
					if holding {
						held.WriteString(chunk.Message.Content)
						if !heldForGood && !mayBeTextToolCall(held.String()) {
							emit(held.String())
							held.Reset()
							holding = false
						}
					} else if !tools {
						emit(chunk.Message.Content)
					} else {
						tail.WriteString(chunk.Message.Content)
						t := tail.String()
						tail.Reset()
						if i := textToolMarker(t); i >= 0 {
							emit(t[:i])
							held.WriteString(t[i:])
							holding, heldForGood = true, true
						} else {
							keep := markerOverlap(t)
							emit(t[:len(t)-keep])
							tail.WriteString(t[len(t)-keep:])
						}
					}
				}
				if chunk.Done {
					j.evalCount += chunk.EvalCount
					j.evalDurNs += chunk.EvalDuration
				}
				j.mu.Unlock()
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				j.finish("")
				return nil, "", false
			}
			if err != io.EOF {
				j.finish("Connection to Ollama was lost: " + err.Error())
				return nil, "", false
			}
			if held.Len() > 0 {
				if tc := parseTextToolCalls(held.String()); len(tc) > 0 && len(calls) == 0 {
					return tc, strings.TrimSuffix(text.String(), held.String()), true
				}
				j.mu.Lock()
				emit(held.String())
				j.mu.Unlock()
			}
			if tail.Len() > 0 {
				j.mu.Lock()
				emit(tail.String())
				j.mu.Unlock()
			}
			return calls, text.String(), true
		}
	}
}

// GET /api/chat/poll?job=&c=&t=: reply text after byte offsets c (content) and t (thinking).
func handleChatPoll(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	j := getJob(q.Get("job"))
	if j == nil {
		writeJSON(w, 404, map[string]any{"error": "This reply is no longer available."})
		return
	}
	co, _ := strconv.Atoi(q.Get("c"))
	to, _ := strconv.Atoi(q.Get("t"))

	deadline := time.Now().Add(chatPollWait)
	for {
		j.mu.Lock()
		news := j.done || j.content.Len() > co || j.thinking.Len() > to || j.pending != nil
		if news || time.Now().After(deadline) {
			c, t := j.content.String(), j.thinking.String()
			if co < 0 || co > len(c) {
				co = len(c)
			}
			if to < 0 || to > len(t) {
				to = len(t)
			}
			var thinkMs int64
			if !j.thinkStart.IsZero() {
				end := j.thinkEnd
				if end.IsZero() {
					end = time.Now()
				}
				thinkMs = end.Sub(j.thinkStart).Milliseconds()
			}
			steps := append([]toolStep{}, j.steps...)
			var pending any
			if j.pending != nil {
				p := *j.pending
				pending = p
			}
			out := map[string]any{
				"pending": pending,
				"steps":   steps,
				"content": c[co:], "thinking": t[to:], "c": len(c), "t": len(t),
				"done": j.done, "stopped": j.stopped, "error": j.errMsg,
				"eval_count": j.evalCount, "eval_duration": j.evalDurNs, "think_ms": thinkMs, "gpu_pct": j.gpuPct,
				"cloud": j.cloud, "prompt_tokens": j.promptTokens, "checking": j.checking,
			}
			j.mu.Unlock()
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, 200, out)
			return
		}
		j.mu.Unlock()
		select {
		case <-r.Context().Done():
			return
		case <-time.After(60 * time.Millisecond):
		}
	}
}

var (
	forcedMu  sync.Mutex
	forcedCPU = map[string]bool{}
	autoSeen  = map[string]bool{}
)

// firstAutoUse reports whether this is the model's first use in automatic mode.
func firstAutoUse(model string) bool {
	forcedMu.Lock()
	defer forcedMu.Unlock()
	if autoSeen[model] {
		return false
	}
	autoSeen[model] = true
	return true
}

// markForcedCPU records whether the model is loaded CPU-only and returns the previous state.
func markForcedCPU(model string, on bool) (was bool) {
	forcedMu.Lock()
	defer forcedMu.Unlock()
	was = forcedCPU[model]
	if on {
		forcedCPU[model] = true
	} else {
		delete(forcedCPU, model)
	}
	return was
}

func unloadModel(model string) {
	body, _ := json.Marshal(map[string]any{"model": model, "keep_alive": 0})
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Post(ollamaBase+"/api/generate", "application/json", bytes.NewReader(body))
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
}

// startCloudReply starts a reply from a configured cloud model.
func startCloudReply(w http.ResponseWriter, r *http.Request, ref string, msgs []json.RawMessage, chat string, sel *chatFiles) {
	cc := loadCloud()
	cm, ok := cc.find(ref)
	switch {
	case !cc.Enabled:
		writeJSON(w, 403, map[string]any{"error": cloudOffMsg})
		return
	case !ok:
		writeJSON(w, 404, map[string]any{"error": "This cloud model is no longer set up on the PC."})
		return
	case isTunnelRequest(r) && !cc.Remote:
		writeJSON(w, 403, map[string]any{"error": "Cloud models can be used only on the PC itself."})
		return
	}
	key, err := revealSecret(cm.Key)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": "The stored key for this model cannot be read on this PC. Remove the model and add it again."})
		return
	}
	cr := chatRun{model: ref, messages: msgs}
	if cc.Files {
		ac := loadAccess()
		if folders := chosenFolders(ac, sel); len(folders) > 0 {
			cr.folders = folders
			cr.writable = chosenWritable(ac, sel)
			cr.auto = chosenAuto(ac, sel)
			cr.tools = chatToolDefs(len(cr.writable) > 0)
			sys, _ := json.Marshal(map[string]string{"role": "system", "content": chatToolSystemPrompt(folders, cr.writable, cr.auto)})
			cr.messages = append([]json.RawMessage{sys}, cr.messages...)
		}
	}
	sweepJobs()
	ctx, cancel := context.WithCancel(context.Background())
	job := &chatJob{cancel: cancel, model: ref, gpuPct: -1, chat: chat, cloud: true}
	id := randHex(8)
	jobsMu.Lock()
	jobs[id] = job
	jobsMu.Unlock()
	go job.runCloud(ctx, cr, cm, key)
	writeJSON(w, 200, map[string]any{"job": id})
}

// askWrite shows one pending change to the user and waits for the answer.
func (j *chatJob) askWrite(ctx context.Context, p pendingWrite) bool {
	p.ID = randHex(4)
	ch := make(chan bool, 1)
	j.mu.Lock()
	if j.denied {
		j.mu.Unlock()
		return false
	}
	j.pending, j.decide = &p, ch
	j.mu.Unlock()
	ok := false
	select {
	case ok = <-ch:
	case <-ctx.Done():
	case <-time.After(writeAskTimeout):
	}
	j.mu.Lock()
	j.pending, j.decide = nil, nil
	if !ok {
		j.denied = true
	}
	j.mu.Unlock()
	return ok
}

// POST /api/chat/approve {job, id, allow}: the user's answer to one pending change.
func handleChatApprove(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	var in struct {
		Job   string `json:"job"`
		ID    string `json:"id"`
		Allow bool   `json:"allow"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in)
	answered := false
	if j := getJob(in.Job); j != nil {
		j.mu.Lock()
		if j.pending != nil && j.pending.ID == in.ID && j.decide != nil {
			select {
			case j.decide <- in.Allow:
				answered = true
			default:
			}
		}
		j.mu.Unlock()
	}
	writeJSON(w, 200, map[string]any{"ok": answered})
}

// loadedGPUPercent returns the percent of the loaded model in graphics memory, or -1.
func loadedGPUPercent(model string) int {
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Get(ollamaBase + "/api/ps")
	if err != nil {
		return -1
	}
	defer resp.Body.Close()
	var ps struct {
		Models []struct {
			Name     string `json:"name"`
			Size     int64  `json:"size"`
			SizeVRAM int64  `json:"size_vram"`
		} `json:"models"`
	}
	if json.NewDecoder(resp.Body).Decode(&ps) != nil {
		return -1
	}
	for _, m := range ps.Models {
		if m.Name == model && m.Size > 0 {
			return int((m.SizeVRAM*100 + m.Size/2) / m.Size)
		}
	}
	return -1
}

// POST /api/chat/stop {job}
func handleChatStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	var in struct {
		Job string `json:"job"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in)
	if j := getJob(in.Job); j != nil {
		j.mu.Lock()
		j.stopped = true
		j.mu.Unlock()
		j.cancel()
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
