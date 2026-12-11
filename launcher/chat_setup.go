// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

// Chat tab setup: Ollama install, models folder and model downloads.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const ollamaInstallerURL = "https://ollama.com/download/OllamaSetup.exe"

func registerChatSetupRoutes(mux *http.ServeMux) {
	chatRoute(mux, "/api/chat/setup", handleChatSetup)
	chatRoute(mux, "/api/chat/engine_install", handleEngineInstall)
	chatRoute(mux, "/api/chat/engine_cancel", handleEngineCancel)
	chatRoute(mux, "/api/chat/models_dir", handleModelsDir)
	chatRoute(mux, "/api/chat/model_info", handleModelInfo)
	chatRoute(mux, "/api/chat/hf", handleHF)
	chatRoute(mux, "/api/chat/library", handleLibrary)
	chatRoute(mux, "/api/chat/pull", handlePull)
	chatRoute(mux, "/api/chat/pull_cancel", handlePullCancel)
	chatRoute(mux, "/api/chat/pull_dismiss", handlePullDismiss)
	chatRoute(mux, "/api/chat/model_delete", handleModelDelete)
	go func() {
		time.Sleep(3 * time.Second)
		resumePulls()
	}()
}

type catalogModel struct {
	Name    string  `json:"name"`
	Title   string  `json:"title"`
	Note    string  `json:"note"`
	SizeGB  float64 `json:"size_gb"`
	Think   bool    `json:"think"`
	License string  `json:"license"`
	Link    string  `json:"link"`
}

var chatCatalog = []catalogModel{
	{"qwen3:4b", "Qwen3 4B", "Small and fast. A good start for a PC without a strong graphics card.", 2.5, true, "Apache-2.0", "https://ollama.com/library/qwen3"},
	{"qwen3:8b", "Qwen3 8B", "Balanced general model: writing, questions, simple code.", 5.2, true, "Apache-2.0", "https://ollama.com/library/qwen3"},
	{"qwen3:14b", "Qwen3 14B", "Stronger answers; needs a graphics card with 12 GB or a lot of patience.", 9.3, true, "Apache-2.0", "https://ollama.com/library/qwen3"},
	{"deepseek-r1:8b", "DeepSeek-R1 8B", "Reasoning model: always thinks before it answers.", 5.2, true, "MIT", "https://ollama.com/library/deepseek-r1"},
	{"qwen2.5-coder:7b", "Qwen2.5 Coder 7B", "Tuned for writing and explaining code.", 4.7, false, "Apache-2.0", "https://ollama.com/library/qwen2.5-coder"},
}

// modelNeedGB estimates the memory in GB needed to run a model of this size.
func modelNeedGB(sizeGB float64) float64 { return sizeGB*1.15 + 0.8 }

// fitFor returns how a model fits this PC: "gpu", "mix", "cpu" or "no".
func fitFor(sizeGB, ramGB, vramGB float64) string {
	need := modelNeedGB(sizeGB)
	usableRAM := ramGB * 0.6
	switch {
	case vramGB > 0 && need <= vramGB:
		return "gpu"
	case vramGB > 0 && need <= vramGB+usableRAM:
		return "mix"
	case vramGB == 0 && (ramGB == 0 || need <= usableRAM):
		return "cpu"
	default:
		return "no"
	}
}

// driveInfo is one fixed disk offered for the models folder.
type driveInfo struct {
	Root   string `json:"root"`
	Free   uint64 `json:"free"`
	Total  uint64 `json:"total"`
	System bool   `json:"system"`
	Path   string `json:"path"`
}

var modelNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/-]{0,100}(:[a-zA-Z0-9._-]{1,60})?$`)

func defaultModelsDir() string {
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".ollama", "models")
}

// currentModelsDir returns OLLAMA_MODELS when set, otherwise Ollama's default folder.
func currentModelsDir() string {
	if v := strings.TrimSpace(userEnvVar("OLLAMA_MODELS")); v != "" {
		return v
	}
	return defaultModelsDir()
}

func modelsDirFlag() string { return filepath.Join(configDir, "chat_models_dir") }

// modelsDirChosen reports whether the models folder was picked here or OLLAMA_MODELS is set.
func modelsDirChosen() bool {
	if strings.TrimSpace(userEnvVar("OLLAMA_MODELS")) != "" {
		return true
	}
	_, err := os.Stat(modelsDirFlag())
	return err == nil
}

// modelsDirOnDrive returns the models folder for a drive.
func modelsDirOnDrive(root string) string {
	def := defaultModelsDir()
	if strings.EqualFold(filepath.VolumeName(def), filepath.VolumeName(root)) {
		return def
	}
	return filepath.Join(root, "Ollama", "models")
}

func existingAncestor(p string) string {
	for {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		parent := filepath.Dir(p)
		if parent == p {
			return p
		}
		p = parent
	}
}

type installedModel struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Think  bool   `json:"think"`
	Vision bool   `json:"vision"`
}

func listInstalled() []installedModel {
	out := []installedModel{}
	resp, err := (&http.Client{Timeout: 8 * time.Second}).Get(ollamaBase + "/api/tags")
	if err != nil {
		return out
	}
	defer resp.Body.Close()
	var tags struct {
		Models []struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
		} `json:"models"`
	}
	if json.NewDecoder(resp.Body).Decode(&tags) != nil {
		return out
	}
	for _, m := range tags.Models {
		caps := modelCaps(m.Name)
		out = append(out, installedModel{m.Name, m.Size, hasCap(caps, "thinking"), hasCap(caps, "vision")})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

type engineJob struct {
	mu     sync.Mutex
	state  string // "", "downloading", "verifying", "installing", "starting", "done", "error"
	done   int64
	total  int64
	errMsg string
	cancel context.CancelFunc
}

var engine engineJob

func (e *engineJob) set(state, errMsg string) {
	e.mu.Lock()
	e.state, e.errMsg = state, errMsg
	e.mu.Unlock()
}

func (e *engineJob) active() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state != "" && e.state != "done" && e.state != "error"
}

func (e *engineJob) snapshot() map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	return map[string]any{"state": e.state, "done": e.done, "total": e.total, "error": e.errMsg}
}

func handleEngineInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	if !engineInstallSupported {
		writeJSON(w, 400, map[string]any{"error": "Automatic install is available on Windows only. Install Ollama from ollama.com/download."})
		return
	}
	if findOllama() != "" {
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	engine.mu.Lock()
	if engine.state != "" && engine.state != "done" && engine.state != "error" {
		engine.mu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	engine.state, engine.errMsg, engine.done, engine.total, engine.cancel = "downloading", "", 0, 0, cancel
	engine.mu.Unlock()
	go runEngineInstall(ctx)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func handleEngineCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	engine.mu.Lock()
	if engine.state == "downloading" && engine.cancel != nil {
		engine.cancel()
	}
	if engine.state == "error" {
		engine.state, engine.errMsg = "", ""
	}
	engine.mu.Unlock()
	writeJSON(w, 200, map[string]any{"ok": true})
}

func runEngineInstall(ctx context.Context) {
	tmp := filepath.Join(os.TempDir(), "plypad-OllamaSetup.exe")
	defer os.Remove(tmp)

	if err := downloadFile(ctx, ollamaInstallerURL, tmp); err != nil {
		if ctx.Err() != nil {
			engine.set("", "")
			return
		}
		engine.set("error", "The download failed: "+err.Error())
		return
	}
	engine.set("verifying", "")
	if err := verifyOllamaInstaller(tmp); err != nil {
		engine.set("error", "The downloaded installer did not pass the publisher check, so it was not run. "+err.Error())
		return
	}
	engine.set("installing", "")
	if err := runInstallerSilent(tmp); err != nil {
		engine.set("error", "The Ollama installer failed: "+err.Error())
		return
	}
	engine.set("starting", "")
	for i := 0; i < 30 && !ollamaUp(); i++ {
		time.Sleep(500 * time.Millisecond)
	}
	if up, installed := ensureOllama(); !installed {
		engine.set("error", "The installer finished, but Ollama was not found afterwards.")
		return
	} else if !up {
		engine.set("error", "Ollama was installed but did not start. Start it from the Start menu and check again.")
		return
	}
	engine.set("done", "")
}

func downloadFile(ctx context.Context, url, dest string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return errors.New("server answered " + resp.Status)
	}
	if free, ok := freeBytes(filepath.Dir(dest)); ok && resp.ContentLength > 0 && free < uint64(resp.ContentLength)*2 {
		return errors.New("not enough free space on the system disk")
	}
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	engine.mu.Lock()
	engine.total = resp.ContentLength
	engine.mu.Unlock()

	buf := make([]byte, 256<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				return werr
			}
			engine.mu.Lock()
			engine.done += int64(n)
			engine.mu.Unlock()
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			return rerr
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	engine.mu.Lock()
	short := engine.total > 0 && engine.done != engine.total
	engine.mu.Unlock()
	if short {
		return errors.New("the file arrived incomplete")
	}
	return nil
}

type pullJob struct {
	mu        sync.Mutex
	name      string
	status    string
	layers    map[string][2]int64 // digest -> {total, completed}
	done      bool
	cancelled bool
	errMsg    string
	cancel    context.CancelFunc
	owner     string
	finished  time.Time
	rateAt    time.Time
	rateBytes int64
	speed     float64 // bytes per second; -1 = not known yet
}

const pullRateWindow = 5 * time.Second

// pullSpeed updates and returns the download speed.
func (p *pullJob) pullSpeed(completed int64, now time.Time) float64 {
	switch {
	case p.rateAt.IsZero() || completed < p.rateBytes:
		p.rateAt, p.rateBytes, p.speed = now, completed, -1
	case now.Sub(p.rateAt) >= pullRateWindow:
		p.speed = float64(completed-p.rateBytes) / now.Sub(p.rateAt).Seconds()
		p.rateAt, p.rateBytes = now, completed
	}
	return p.speed
}

var (
	pullsMu sync.Mutex
	pulls   = map[string]*pullJob{}
)

func (p *pullJob) snapshot() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	var total, completed int64
	for _, l := range p.layers {
		total += l[0]
		completed += l[1]
	}
	speed := float64(-1)
	if !p.done && total > 0 {
		speed = p.pullSpeed(completed, time.Now())
	}
	return map[string]any{"name": p.name, "status": p.status, "total": total, "completed": completed, "done": p.done, "error": p.errMsg, "owner": p.owner, "speed": speed}
}

func activePulls() int {
	pullsMu.Lock()
	defer pullsMu.Unlock()
	n := 0
	for _, p := range pulls {
		p.mu.Lock()
		if !p.done {
			n++
		}
		p.mu.Unlock()
	}
	return n
}

func handlePull(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	var in struct {
		Name  string `json:"name"`
		Owner string `json:"owner"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in)
	name := normalizeModelName(in.Name)
	if msg := modelNameProblem(name); msg != "" {
		writeJSON(w, 400, map[string]any{"error": msg})
		return
	}
	if up, _ := ensureOllama(); !up {
		writeJSON(w, 503, map[string]any{"error": "Ollama is not running on this PC."})
		return
	}
	switch size, st := registrySize(name); st {
	case 404:
		writeJSON(w, 404, map[string]any{"error": notFoundMessage(name)})
		return
	case 200:
		dir := currentModelsDir()
		if free, ok := freeBytes(existingAncestor(dir)); ok && free < uint64(size)+500<<20 {
			writeJSON(w, 400, map[string]any{"error": fmt.Sprintf("Not enough free space: this model is %.1f GB, and %s has %.1f GB free.", float64(size)/1e9, dir, float64(free)/1e9)})
			return
		}
	}
	startPull(name, in.Owner)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// startPull begins a download unless the same one is already running.
func startPull(name, owner string) {
	pullsMu.Lock()
	if old, ok := pulls[name]; ok {
		old.mu.Lock()
		running := !old.done
		old.mu.Unlock()
		if running {
			pullsMu.Unlock()
			return
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	job := &pullJob{name: name, status: "starting", layers: map[string][2]int64{}, cancel: cancel, owner: owner}
	pulls[name] = job
	pullsMu.Unlock()
	rememberPull(name, true)
	go job.run(ctx)
}

var pullsFileMu sync.Mutex

func pullsFile() string { return filepath.Join(configDir, "chat_pulls.json") }

func savedPulls() []string {
	var names []string
	if b, err := os.ReadFile(pullsFile()); err == nil {
		_ = json.Unmarshal(b, &names)
	}
	return names
}

func rememberPull(name string, on bool) {
	pullsFileMu.Lock()
	defer pullsFileMu.Unlock()
	names := []string{}
	for _, n := range savedPulls() {
		if n != name {
			names = append(names, n)
		}
	}
	if on {
		names = append(names, name)
	}
	if len(names) == 0 {
		_ = os.Remove(pullsFile())
		return
	}
	b, _ := json.Marshal(names)
	_ = os.WriteFile(pullsFile(), b, 0o600)
}

// resumePulls continues the downloads a previous run of the program left unfinished.
func resumePulls() {
	names := savedPulls()
	if len(names) == 0 {
		return
	}
	if chatJobsRunning() == 0 && findOllama() != "" {
		stopOllama()
	}
	if up, _ := ensureOllama(); !up {
		return
	}
	for _, n := range names {
		if modelNameProblem(n) == "" {
			startPull(n, "")
		} else {
			rememberPull(n, false)
		}
	}
}

func (p *pullJob) finish(errMsg string) {
	rememberPull(p.name, false)
	p.mu.Lock()
	p.done = true
	p.finished = time.Now()
	if !p.cancelled {
		p.errMsg = errMsg
	}
	p.mu.Unlock()
	if errMsg == "" || p.cancelled {
		pullsMu.Lock()
		if pulls[p.name] == p {
			delete(pulls, p.name)
		}
		pullsMu.Unlock()
	}
	capsMu.Lock()
	delete(capsCache, p.name)
	capsMu.Unlock()
}

func (p *pullJob) run(ctx context.Context) {
	defer p.cancel()
	body, _ := json.Marshal(map[string]any{"model": p.name, "stream": true})
	req, err := http.NewRequestWithContext(ctx, "POST", ollamaBase+"/api/pull", bytes.NewReader(body))
	if err != nil {
		p.finish(err.Error())
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		p.finish("Cannot reach Ollama: " + err.Error())
		return
	}
	defer resp.Body.Close()

	rd := bufio.NewReaderSize(resp.Body, 64<<10)
	success := false
	for {
		line, rerr := rd.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var c struct {
				Status    string `json:"status"`
				Digest    string `json:"digest"`
				Total     int64  `json:"total"`
				Completed int64  `json:"completed"`
				Error     string `json:"error"`
			}
			if json.Unmarshal(line, &c) == nil {
				if c.Error != "" {
					msg := c.Error
					if isHFName(p.name) {
						p.mu.Lock()
						p.status = "putting the model together"
						p.mu.Unlock()
						if hfAssemble(ctx, p.name) {
							p.finish("")
							return
						}
						msg = "Hugging Face could not deliver this model completely (" + firstWords(c.Error, 80) + "). Try another variant or another repository of the same model."
					} else if strings.Contains(msg, "not found") || strings.Contains(msg, "does not exist") || strings.Contains(msg, "manifest") {
						msg = notFoundMessage(p.name)
					}
					p.finish(msg)
					return
				}
				p.mu.Lock()
				p.status = c.Status
				if c.Digest != "" && c.Total > 0 {
					p.layers[c.Digest] = [2]int64{c.Total, c.Completed}
				}
				p.mu.Unlock()
				if c.Status == "success" {
					success = true
				}
			}
		}
		if rerr != nil {
			switch {
			case success || ctx.Err() != nil:
				p.finish("")
			case rerr == io.EOF:
				p.finish("The download stopped before it finished. Try again - it continues from where it stopped.")
			default:
				p.finish("The download was interrupted: " + rerr.Error())
			}
			return
		}
	}
}

// modelNameProblem returns why a name cannot be installed here, or "".
func modelNameProblem(name string) string {
	if !modelNameRe.MatchString(name) {
		return "That does not look like a model name. Example: qwen3:8b"
	}
	if isCloudName(name) {
		return "\"" + name + "\"" + cloudOnlyMsg
	}
	return ""
}

// registrySize returns a model's size from the Ollama registry and the HTTP status (0 if unreachable).
func registrySize(name string) (size int64, status int) {
	if isHFName(name) {
		return hfManifestSize(name)
	}
	base, tag := name, "latest"
	if i := strings.LastIndex(name, ":"); i >= 0 {
		base, tag = name[:i], name[i+1:]
	}
	if !strings.Contains(base, "/") {
		base = "library/" + base
	}
	req, err := http.NewRequest("GET", "https://registry.ollama.ai/v2/"+base+"/manifests/"+tag, nil)
	if err != nil {
		return 0, 0
	}
	req.Header.Set("Accept", "application/vnd.docker.distribution.manifest.v2+json")
	resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		return 0, 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		if resp.StatusCode == 404 {
			return 0, 404
		}
		return 0, 0
	}
	var m struct {
		Config struct {
			Size int64 `json:"size"`
		} `json:"config"`
		Layers []struct {
			Size int64 `json:"size"`
		} `json:"layers"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&m) != nil || len(m.Layers) == 0 {
		return 0, 0
	}
	size = m.Config.Size
	for _, l := range m.Layers {
		size += l.Size
	}
	return size, 200
}

// GET /api/chat/model_info?name=: size and fit of a model before download.
func handleModelInfo(w http.ResponseWriter, r *http.Request) {
	name := normalizeModelName(r.URL.Query().Get("name"))
	if msg := modelNameProblem(name); msg != "" {
		writeJSON(w, 200, map[string]any{"error": msg})
		return
	}
	size, st := registrySize(name)
	if st == 404 {
		writeJSON(w, 200, map[string]any{"error": notFoundMessage(name)})
		return
	}
	dir := currentModelsDir()
	free, _ := freeBytes(existingAncestor(dir))
	out := map[string]any{"name": name, "known": st == 200, "size": size, "free": free, "models_dir": dir}
	if st == 200 {
		out["fit"] = fitFor(float64(size)/1e9, float64(sysRAM())/1e9, float64(sysVRAM())/1e9)
	}
	writeJSON(w, 200, out)
}

// isCloudName reports whether a name carries Ollama's "cloud" tag.
func isCloudName(name string) bool {
	i := strings.LastIndex(name, ":")
	return i >= 0 && (name[i+1:] == "cloud" || strings.HasSuffix(name[i+1:], "-cloud"))
}

const cloudOnlyMsg = " is one of Ollama's cloud models: it runs on Ollama's servers, not on this PC, so it cannot be installed here. Cloud models are added in the Cloud block below, directly from their provider."

// notFoundMessage returns the error text for a model name that was not found.
func notFoundMessage(name string) string {
	if isHFName(name) {
		return hfNotFoundMsg
	}
	base := name
	if i := strings.LastIndex(name, ":"); i >= 0 {
		base = name[:i]
	}
	if !strings.Contains(base, "/") {
		req, err := http.NewRequest("GET", "https://registry.ollama.ai/v2/library/"+base+"/manifests/cloud", nil)
		if err == nil {
			req.Header.Set("Accept", "application/vnd.docker.distribution.manifest.v2+json")
			if resp, err := (&http.Client{Timeout: 6 * time.Second}).Do(req); err == nil {
				resp.Body.Close()
				if resp.StatusCode == 200 {
					return "\"" + base + "\"" + cloudOnlyMsg
				}
			}
		}
	}
	return "Ollama has no model called \"" + name + "\". Check the name on ollama.com/library."
}

func pullByName(w http.ResponseWriter, r *http.Request) *pullJob {
	var in struct {
		Name string `json:"name"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in)
	pullsMu.Lock()
	defer pullsMu.Unlock()
	return pulls[normalizeModelName(in.Name)]
}

func handlePullCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	if p := pullByName(w, r); p != nil {
		p.mu.Lock()
		p.cancelled = true
		p.mu.Unlock()
		p.cancel()
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// handlePullDismiss clears a failed download's card.
func handlePullDismiss(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	if p := pullByName(w, r); p != nil {
		p.mu.Lock()
		finished := p.done
		p.mu.Unlock()
		if finished {
			pullsMu.Lock()
			if pulls[p.name] == p {
				delete(pulls, p.name)
			}
			pullsMu.Unlock()
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func handleModelDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in)
	if !modelNameRe.MatchString(in.Name) {
		writeJSON(w, 400, map[string]any{"error": "bad model name"})
		return
	}
	body, _ := json.Marshal(map[string]string{"model": in.Name})
	req, _ := http.NewRequest("DELETE", ollamaBase+"/api/delete", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		writeJSON(w, 503, map[string]any{"error": "Cannot reach Ollama."})
		return
	}
	resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 404 {
		writeJSON(w, 500, map[string]any{"error": "Ollama could not delete the model."})
		return
	}
	capsMu.Lock()
	delete(capsCache, in.Name)
	capsMu.Unlock()
	writeJSON(w, 200, map[string]any{"ok": true})
}

// POST /api/chat/models_dir {drive}: sets the models disk and restarts Ollama.
func handleModelsDir(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	var in struct {
		Drive string `json:"drive"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in)
	var root string
	for _, d := range sysDrives() {
		if strings.EqualFold(d.Root, in.Drive) {
			root = d.Root
		}
	}
	if root == "" {
		writeJSON(w, 400, map[string]any{"error": "Choose one of the listed disks."})
		return
	}
	if activePulls() > 0 || chatJobsRunning() > 0 {
		writeJSON(w, 409, map[string]any{"error": "Wait until the current download or reply finishes, then change the disk."})
		return
	}
	target := modelsDirOnDrive(root)
	if err := os.MkdirAll(target, 0o755); err != nil {
		writeJSON(w, 400, map[string]any{"error": "Cannot create " + target + ": " + err.Error()})
		return
	}
	changed := !strings.EqualFold(filepath.Clean(currentModelsDir()), filepath.Clean(target))
	if changed {
		value := target
		if strings.EqualFold(filepath.Clean(target), filepath.Clean(defaultModelsDir())) {
			value = ""
		}
		if err := setUserEnvVar("OLLAMA_MODELS", value); err != nil {
			writeJSON(w, 500, map[string]any{"error": "Could not save the setting: " + err.Error()})
			return
		}
	}
	if changed && findOllama() != "" {
		stopOllama()
		ensureOllama()
	}
	_ = os.WriteFile(modelsDirFlag(), []byte(target), 0o600)
	writeJSON(w, 200, map[string]any{"ok": true, "models_dir": target})
}

func chatJobsRunning() int {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	n := 0
	for _, j := range jobs {
		j.mu.Lock()
		if !j.done {
			n++
		}
		j.mu.Unlock()
	}
	return n
}

func handleChatSetup(w http.ResponseWriter, r *http.Request) {
	installed := findOllama() != ""
	running := ollamaUp()
	if running && healModelsDir() {
		running = ollamaUp()
	}
	if running {
		installed = true
	}
	ramGB := float64(sysRAM()) / 1e9
	vramGB := float64(sysVRAM()) / 1e9

	models := []installedModel{}
	if running {
		models = listInstalled()
	}
	have := map[string]bool{}
	for _, m := range models {
		have[m.Name] = true
	}

	type catalogOut struct {
		catalogModel
		Fit       string `json:"fit"`
		Installed bool   `json:"installed"`
		Best      bool   `json:"best"`
	}
	catalog := make([]catalogOut, 0, len(chatCatalog))
	best, bestSize := -1, 0.0
	for i, c := range chatCatalog {
		fit := fitFor(c.SizeGB, ramGB, vramGB)
		catalog = append(catalog, catalogOut{c, fit, have[c.Name], false})
		if strings.HasPrefix(c.Name, "qwen3:") {
			if fit == "gpu" && c.SizeGB > bestSize {
				best, bestSize = i, c.SizeGB
			}
		}
	}
	if best < 0 {
		for i, c := range catalog {
			if c.Fit != "no" {
				best = i
				break
			}
		}
	}
	if best >= 0 {
		catalog[best].Best = true
	}

	pullsMu.Lock()
	for name, p := range pulls {
		p.mu.Lock()
		stale := p.done && time.Since(p.finished) > 2*time.Minute
		p.mu.Unlock()
		if stale {
			delete(pulls, name)
		}
	}
	pullList := make([]map[string]any, 0, len(pulls))
	for _, p := range pulls {
		pullList = append(pullList, p.snapshot())
	}
	pullsMu.Unlock()
	sort.Slice(pullList, func(i, j int) bool { return pullList[i]["name"].(string) < pullList[j]["name"].(string) })

	dir := currentModelsDir()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{
		"os": runtime.GOOS,
		"engine": map[string]any{
			"installed": installed, "running": running, "can_install": engineInstallSupported,
			"job": engine.snapshot(), "size_gb": 2.0,
		},
		"system":       map[string]any{"ram_gb": ramGB, "vram_gb": vramGB},
		"drives":       sysDrives(),
		"models_dir":   dir,
		"models_drive": filepath.VolumeName(dir),
		"dir_chosen":   modelsDirChosen() || len(models) > 0 || len(sysDrives()) == 0,
		"installed":    models,
		"catalog":      catalog,
		"pulls":        pullList,
		"cloud":        cloudPublic(r),
	})
}
