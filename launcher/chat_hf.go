// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

// Hugging Face GGUF models: size lookup and repository search.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var hfBase = "https://huggingface.co"

func isHFName(name string) bool { return strings.HasPrefix(name, "hf.co/") }

// normalizeModelName converts a pasted link or name to a lower-case Ollama model name.
func normalizeModelName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	for _, p := range []string{"www.huggingface.co/", "huggingface.co/", "hf.co/"} {
		if !strings.HasPrefix(s, p) {
			continue
		}
		rest := s[len(p):]
		if i := strings.IndexAny(rest, "?#"); i >= 0 {
			rest = rest[:i]
		}
		tag := ""
		if i := strings.LastIndex(rest, ":"); i >= 0 {
			rest, tag = rest[:i], rest[i:]
		}
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		if len(parts) >= 2 {
			rest = parts[0] + "/" + parts[1]
		}
		return "hf.co/" + rest + tag
	}
	return s
}

// hfSplit: "hf.co/author/repo:tag" -> "author/repo", "tag" (tag "latest" when absent).
func hfSplit(name string) (repo, tag string) {
	repo, tag = strings.TrimPrefix(name, "hf.co/"), "latest"
	if i := strings.LastIndex(repo, ":"); i >= 0 {
		repo, tag = repo[:i], repo[i+1:]
	}
	return repo, tag
}

type hfAnswer struct {
	at     time.Time
	status int
	body   []byte
}

var (
	hfMu           sync.Mutex
	hfAnswers      = map[string]hfAnswer{}
	hfLimitedUntil time.Time
)

const hfRemember = 10 * time.Minute

func hfLimitMsg() string {
	hfMu.Lock()
	defer hfMu.Unlock()
	left := time.Until(hfLimitedUntil)
	if left <= 0 {
		return ""
	}
	return fmt.Sprintf("Hugging Face limits how many requests one address may make, and this PC has reached the limit. Try again in %d seconds.", int(left.Seconds())+1)
}

// hfFetch performs a cached GET; status 0 means unreachable, 429 means rate limited.
func hfFetch(path, accept string) (int, []byte) {
	key := accept + " " + path
	hfMu.Lock()
	if a, ok := hfAnswers[key]; ok && time.Since(a.at) < hfRemember {
		hfMu.Unlock()
		return a.status, a.body
	}
	limited := time.Now().Before(hfLimitedUntil)
	hfMu.Unlock()
	if limited {
		return 429, nil
	}
	req, err := http.NewRequest("GET", hfBase+path, nil)
	if err != nil {
		return 0, nil
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return 0, nil
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	hfMu.Lock()
	defer hfMu.Unlock()
	switch {
	case resp.StatusCode == 429:
		wait := 60
		if n, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && n > 0 && n <= 900 {
			wait = n
		}
		hfLimitedUntil = time.Now().Add(time.Duration(wait) * time.Second)
		return 429, nil
	case resp.StatusCode == 200 || (resp.StatusCode >= 400 && resp.StatusCode < 500):
		if len(hfAnswers) > 2000 {
			hfAnswers = map[string]hfAnswer{}
		}
		hfAnswers[key] = hfAnswer{time.Now(), resp.StatusCode, body}
	}
	return resp.StatusCode, body
}

// hfManifestSize returns the total size of a Hugging Face model; status 404 if not served.
func hfManifestSize(name string) (size int64, status int) {
	repo, tag := hfSplit(name)
	st, body := hfFetch("/v2/"+repo+"/manifests/"+url.PathEscape(tag), "application/vnd.docker.distribution.manifest.v2+json")
	switch st {
	case 200:
	case 400, 401, 403, 404:
		return 0, 404
	default:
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
	if json.Unmarshal(body, &m) != nil || len(m.Layers) == 0 {
		return 0, 0
	}
	size = m.Config.Size
	for _, l := range m.Layers {
		size += l.Size
	}
	return size, 200
}

const hfNotFoundMsg = "Hugging Face has no public GGUF model with this name. The repository must be public and hold GGUF files, and what follows the colon must be one of its quantizations (for example :q4_k_m)."

var (
	hfQuantRe = regexp.MustCompile(`(?i)(?:^|[-._])((?:i?q\d[a-z0-9_]*)|bf16|f16|f32)\.gguf$`)
	hfSplitRe = regexp.MustCompile(`(?i)-\d{5}-of-\d{5}\.gguf$`)
	hfRepoRe  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,95}/[a-zA-Z0-9][a-zA-Z0-9._-]{0,95}$`)
)

func hfGet(path string, out any) int {
	st, body := hfFetch(path, "")
	if st != 200 {
		return st
	}
	if json.Unmarshal(body, out) != nil {
		return 0
	}
	return 200
}

// hfCapture buffers a response.
type hfCapture struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *hfCapture) Header() http.Header         { return c.header }
func (c *hfCapture) WriteHeader(code int)        { c.status = code }
func (c *hfCapture) Write(b []byte) (int, error) { return c.body.Write(b) }

func handleHF(w http.ResponseWriter, r *http.Request) {
	if msg := hfLimitMsg(); msg != "" {
		writeJSON(w, 200, map[string]any{"error": msg})
		return
	}
	c := &hfCapture{header: http.Header{}, status: 200}
	hfLookup(c, r)
	if msg := hfLimitMsg(); msg != "" && bytes.Contains(c.body.Bytes(), []byte(`"error"`)) {
		writeJSON(w, 200, map[string]any{"error": msg})
		return
	}
	for k, v := range c.header {
		w.Header()[k] = v
	}
	w.WriteHeader(c.status)
	w.Write(c.body.Bytes())
}

// GET /api/chat/hf?q=: lists a repository's GGUF files or searches repositories.
func hfLookup(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" || len(q) > 300 {
		writeJSON(w, 200, map[string]any{"error": "Paste a link to a Hugging Face repository, or type a name to search."})
		return
	}
	repo := ""
	if n := normalizeModelName(q); isHFName(n) {
		repo, _ = hfSplit(n)
	} else if hfRepoRe.MatchString(q) {
		repo = q
	}
	if repo == "" {
		hfSearch(w, q)
		return
	}
	if !hfRepoRe.MatchString(repo) {
		writeJSON(w, 200, map[string]any{"error": "That does not look like a repository. Example: bartowski/Llama-3.2-3B-Instruct-GGUF"})
		return
	}
	var info struct {
		ID       string `json:"id"`
		Private  bool   `json:"private"`
		Gated    any    `json:"gated"`
		Kind     string `json:"pipeline_tag"`
		Tags     []string
		Siblings []struct {
			Name string `json:"rfilename"`
			Size int64  `json:"size"`
		} `json:"siblings"`
	}
	switch st := hfGet("/api/models/"+repo+"?blobs=true", &info); st {
	case 200:
	case 0:
		writeJSON(w, 200, map[string]any{"error": "Hugging Face could not be reached. Check the internet connection of the PC."})
		return
	default:
		writeJSON(w, 200, map[string]any{"error": "Hugging Face has no public repository called \"" + repo + "\"."})
		return
	}
	if gated, isBool := info.Gated.(bool); info.Private || !isBool || gated {
		writeJSON(w, 200, map[string]any{"error": "\"" + info.ID + "\" can be downloaded only after signing in to Hugging Face and accepting its terms. Such repositories are not supported here."})
		return
	}
	names := make([]hfSibling, len(info.Siblings))
	for i, f := range info.Siblings {
		names[i] = hfSibling{f.Name, f.Size}
	}
	cands, extras, _ := hfCandidates(names)
	if len(cands) == 0 && len(extras) == 0 {
		if !hfChatKinds[info.Kind] {
			writeJSON(w, 200, map[string]any{"error": hfNotChatMsg(info.ID, info.Kind)})
			return
		}
		why := "\"" + info.ID + "\" is the original model: it has no GGUF files, so it cannot be installed as it is. "
		if others := hfUsable(hfConversions(info.ID), info.ID); len(others) > 0 {
			writeJSON(w, 200, map[string]any{"results": others, "note": why + "These repositories hold GGUF versions of it:"})
		} else {
			writeJSON(w, 200, map[string]any{"error": why + "No repository with a GGUF version of it was found on Hugging Face."})
		}
		return
	}

	base := "hf.co/" + strings.ToLower(info.ID)
	good, bad := []hfFile{}, []hfFile{}
	note := ""
	if !hfChatKinds[info.Kind] {
		why := hfKindReason(info.Kind)
		for _, c := range cands {
			bad = append(bad, hfFile{Quant: c.quant, Size: c.size, Bad: why})
		}
		note = hfNotChatMsg(info.ID, info.Kind)
	} else {
		installed := map[string]bool{}
		for _, m := range listInstalled() {
			installed[strings.ToLower(m.Name)] = true
		}
		ram, vram := float64(sysRAM())/1e9, float64(sysVRAM())/1e9
		checked := make([]hfFile, len(cands))
		var wg sync.WaitGroup
		slots := make(chan struct{}, 6)
		for i, c := range cands {
			wg.Add(1)
			go func(i int, c hfCand) {
				defer wg.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				name := base + ":" + strings.ToLower(c.quant)
				if size, st := hfManifestSize(name); st == 200 {
					checked[i] = hfFile{Name: name, Quant: c.quant, Size: size, Fit: fitFor(float64(size)/1e9, ram, vram), Installed: installed[name]}
				} else {
					checked[i] = hfFile{Quant: c.quant, Size: c.size, Bad: hfBadUnserved}
				}
			}(i, c)
		}
		wg.Wait()
		for _, f := range checked {
			if f.Bad == "" {
				good = append(good, f)
			} else {
				bad = append(bad, f)
			}
		}
	}
	for _, x := range extras {
		bad = append(bad, hfFile{Quant: x.label, Size: x.size, Bad: x.why})
	}
	sort.SliceStable(good, func(i, j int) bool { return good[i].Size < good[j].Size })
	sort.SliceStable(bad, func(i, j int) bool { return bad[i].Size < bad[j].Size })

	out := map[string]any{"repo": info.ID, "link": "https://huggingface.co/" + info.ID, "files": append(good, bad...)}
	for _, t := range info.Tags {
		if strings.HasPrefix(t, "license:") {
			out["license"] = strings.TrimPrefix(t, "license:")
		}
	}
	if len(good) == 0 && note == "" {
		others := hfUsable(hfSameModel(info.ID, info.Tags), info.ID)
		note = "Nothing in \"" + info.ID + "\" can be installed with Ollama."
		if len(others) > 0 {
			note += " These repositories hold the same model in a form that can be installed:"
			out["others"] = others
		}
	}
	if note != "" {
		out["note"] = note
	}
	dir := currentModelsDir()
	free, _ := freeBytes(existingAncestor(dir))
	out["free"], out["models_dir"] = free, dir
	writeJSON(w, 200, out)
}

type hfFile struct {
	Name      string `json:"name,omitempty"`
	Quant     string `json:"quant"`
	Size      int64  `json:"size"`
	Fit       string `json:"fit,omitempty"`
	Installed bool   `json:"installed"`
	Bad       string `json:"bad,omitempty"`
}

const (
	hfBadAddOn    = "Add-on to a model, not a model - cannot chat"
	hfBadSplit    = "Split into parts - Ollama cannot download it"
	hfBadUnserved = "Hugging Face does not offer this file to Ollama"
	hfBadNoModel  = "No model file that Ollama could install"
	hfBadNoGGUF   = "Not in GGUF form - Ollama cannot run it"
)

// hfChatKinds lists the pipeline tags treated as chat models.
var hfChatKinds = map[string]bool{
	"": true, "text-generation": true, "image-text-to-text": true, "text2text-generation": true, "conversational": true,
	"any-to-any": true, "audio-text-to-text": true, "video-text-to-text": true, "question-answering": true,
}

var hfKindWords = map[string]string{
	"text-to-image": "makes pictures from text", "image-to-image": "edits pictures", "text-to-video": "makes video", "image-to-video": "makes video",
	"text-to-speech": "turns text into speech", "text-to-audio": "makes sound", "automatic-speech-recognition": "turns speech into text",
	"feature-extraction": "turns text into numbers for search", "sentence-similarity": "compares texts", "text-ranking": "ranks texts",
}

func hfKindWhat(kind string) string {
	if what := hfKindWords[kind]; what != "" {
		return what
	}
	return "is of the kind \"" + kind + "\""
}

func hfKindReason(kind string) string {
	what := hfKindWhat(kind)
	return strings.ToUpper(what[:1]) + what[1:] + " - not a chat model"
}

func hfNotChatMsg(id, kind string) string {
	return "\"" + id + "\" " + hfKindWhat(kind) + ": it is not a chat model and cannot answer in the chat. Look for a text model."
}

type hfSibling struct {
	Name string
	Size int64
}

type hfCand struct {
	quant string
	size  int64
}

type hfExtra struct {
	label string
	size  int64
	why   string
}

var hfNotAModel = []string{"mmproj", "projector", "imatrix", "lora", "adapter", "mtp", "control-vector", "vocab"}

func hfAddOn(lowName string) bool {
	for _, part := range hfNotAModel {
		if strings.Contains(lowName, part) {
			return true
		}
	}
	return false
}

// hfCandidates splits a repository's GGUF files into installable quantizations and extras.
func hfCandidates(files []hfSibling) (cands []hfCand, extras []hfExtra, hasGGUF bool) {
	seen := map[string]bool{}
	split := map[string]int64{}
	var splitOrder []string
	for _, f := range files {
		low := strings.ToLower(f.Name)
		if !strings.HasSuffix(low, ".gguf") {
			continue
		}
		leaf := f.Name[strings.LastIndex(f.Name, "/")+1:]
		if hfAddOn(low) {
			if !hfSplitRe.MatchString(low) {
				extras = append(extras, hfExtra{leaf, f.Size, hfBadAddOn})
			}
			continue
		}
		hasGGUF = true
		if hfSplitRe.MatchString(low) {
			whole := hfSplitRe.ReplaceAllString(leaf, ".gguf")
			label := strings.TrimSuffix(whole, ".gguf")
			if m := hfQuantRe.FindStringSubmatch(whole); m != nil {
				label = m[1]
			}
			if _, ok := split[label]; !ok {
				splitOrder = append(splitOrder, label)
			}
			split[label] += f.Size
			continue
		}
		if strings.Contains(f.Name, "/") {
			continue
		}
		m := hfQuantRe.FindStringSubmatch(f.Name)
		if m == nil || seen[strings.ToLower(m[1])] || len(m[1]) > 40 {
			continue
		}
		seen[strings.ToLower(m[1])] = true
		cands = append(cands, hfCand{m[1], f.Size})
	}
	var biggestQuant int64
	for _, c := range cands {
		if !hfUnquantized(c.quant) && c.size > biggestQuant {
			biggestQuant = c.size
		}
	}
	kept := cands[:0]
	for _, c := range cands {
		if hfUnquantized(c.quant) && c.size < biggestQuant {
			extras = append(extras, hfExtra{c.quant, c.size, hfBadAddOn})
			continue
		}
		kept = append(kept, c)
	}
	if len(kept) > 60 {
		kept = kept[:60]
	}
	for _, label := range splitOrder {
		if !seen[strings.ToLower(label)] && len(extras) < 60 {
			extras = append(extras, hfExtra{label, split[label], hfBadSplit})
		}
	}
	return kept, extras, hasGGUF
}

func hfUnquantized(quant string) bool {
	q := strings.ToLower(quant)
	return q == "f16" || q == "bf16" || q == "f32"
}

type hfHit struct {
	ID        string `json:"id"`
	Downloads int64  `json:"downloads"`
	Likes     int64  `json:"likes"`
	Bad       string `json:"bad,omitempty"`
}

// hfList searches public repositories with GGUF files; ok is false if unreachable.
func hfList(query string) (hits []hfHit, ok bool) {
	var found []struct {
		ID        string `json:"id"`
		Downloads int64  `json:"downloads"`
		Likes     int64  `json:"likes"`
		Private   bool   `json:"private"`
		Gated     any    `json:"gated"`
		Kind      string `json:"pipeline_tag"`
		Siblings  []struct {
			Name string `json:"rfilename"`
		} `json:"siblings"`
	}
	if hfGet("/api/models?"+query+"&filter=gguf&sort=downloads&direction=-1&limit=20&full=true", &found) != 200 {
		return nil, false
	}
	hits = []hfHit{}
	var files [][]hfSibling
	var kinds []string
	for _, m := range found {
		if m.Private || (m.Gated != nil && m.Gated != false) || !hfRepoRe.MatchString(m.ID) {
			continue
		}
		var fs []hfSibling
		for _, f := range m.Siblings {
			fs = append(fs, hfSibling{Name: f.Name})
		}
		hits = append(hits, hfHit{ID: m.ID, Downloads: m.Downloads, Likes: m.Likes})
		files = append(files, fs)
		kinds = append(kinds, m.Kind)
	}
	hfJudge(hits, files, kinds)
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Bad == "" && hits[j].Bad != "" })
	if len(hits) > 14 {
		hits = hits[:14]
	}
	return hits, true
}

// hfJudge sets Bad on repositories with nothing installable.
func hfJudge(hits []hfHit, files [][]hfSibling, kinds []string) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i := range hits {
		if !hfChatKinds[kinds[i]] {
			hits[i].Bad = hfKindReason(kinds[i])
			continue
		}
		wg.Add(1)
		go func(i int, fs []hfSibling) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			id := hits[i].ID
			if len(fs) == 0 {
				var info struct {
					Siblings []struct {
						Name string `json:"rfilename"`
					} `json:"siblings"`
				}
				if hfGet("/api/models/"+id, &info) != 200 {
					hits[i].Bad = hfBadNoModel
					return
				}
				for _, f := range info.Siblings {
					fs = append(fs, hfSibling{Name: f.Name})
				}
			}
			cands, extras, _ := hfCandidates(fs)
			if len(cands) == 0 {
				hits[i].Bad = hfBadNoModel
				for _, x := range extras {
					if x.why == hfBadSplit {
						hits[i].Bad = hfBadSplit
					}
				}
				return
			}
			if _, st := hfManifestSize("hf.co/" + strings.ToLower(id)); st != 200 {
				hits[i].Bad = hfBadUnserved
			}
		}(i, files[i])
	}
	wg.Wait()
}

// hfUsable returns the installable hits other than except.
func hfUsable(hits []hfHit, except string) []hfHit {
	out := []hfHit{}
	for _, h := range hits {
		if h.Bad == "" && !strings.EqualFold(h.ID, except) {
			out = append(out, h)
		}
	}
	return out
}

func hfSearch(w http.ResponseWriter, q string) {
	hits, ok := hfList("search=" + url.QueryEscape(q))
	if !ok {
		writeJSON(w, 200, map[string]any{"error": "Hugging Face could not be reached. Check the internet connection of the PC."})
		return
	}
	if len(hits) == 0 {
		if plain := hfPlain(q); len(plain) > 0 {
			writeJSON(w, 200, map[string]any{"results": plain,
				"note": "Hugging Face has models with this name, but none of them in GGUF form - the only form Ollama can run. They cannot be installed here:"})
			return
		}
		writeJSON(w, 200, map[string]any{"error": "Nothing found on Hugging Face for \"" + q + "\". Try fewer words, or paste a link to the repository."})
		return
	}
	writeJSON(w, 200, map[string]any{"results": hits})
}

// hfPlain searches all models and marks the results as not GGUF.
func hfPlain(q string) []hfHit {
	var found []struct {
		ID        string `json:"id"`
		Downloads int64  `json:"downloads"`
		Likes     int64  `json:"likes"`
		Private   bool   `json:"private"`
		Gated     any    `json:"gated"`
	}
	if hfGet("/api/models?search="+url.QueryEscape(q)+"&sort=downloads&direction=-1&limit=12", &found) != 200 {
		return nil
	}
	out := []hfHit{}
	for _, m := range found {
		if !m.Private && (m.Gated == nil || m.Gated == false) && hfRepoRe.MatchString(m.ID) {
			out = append(out, hfHit{ID: m.ID, Downloads: m.Downloads, Likes: m.Likes, Bad: hfBadNoGGUF})
		}
	}
	return out
}

// hfConversions finds GGUF repositories made from the given model.
func hfConversions(id string) []hfHit {
	if hits, ok := hfList("filter=" + url.QueryEscape("base_model:quantized:"+id)); ok && len(hfUsable(hits, "")) > 0 {
		return hits
	}
	name := id[strings.Index(id, "/")+1:]
	hits, _ := hfList("search=" + url.QueryEscape(name))
	return hits
}

// hfSameModel finds other repositories with the same base model.
func hfSameModel(id string, tags []string) []hfHit {
	for _, t := range tags {
		if base := strings.TrimPrefix(strings.TrimPrefix(t, "base_model:"), "quantized:"); base != t && hfRepoRe.MatchString(base) {
			if hits := hfConversions(base); len(hfUsable(hits, id)) > 0 {
				return hits
			}
			break
		}
	}
	name := strings.TrimSuffix(strings.TrimSuffix(id[strings.Index(id, "/")+1:], "-GGUF"), "-gguf")
	hits, _ := hfList("search=" + url.QueryEscape(name))
	return hits
}

func firstWords(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// hfAssemble creates a model in Ollama from blobs left by a failed pull.
func hfAssemble(ctx context.Context, name string) bool {
	repo, tag := hfSplit(name)
	st, body := hfFetch("/v2/"+repo+"/manifests/"+url.PathEscape(tag), "application/vnd.docker.distribution.manifest.v2+json")
	if st != 200 {
		return false
	}
	var m struct {
		Layers []struct {
			MediaType string `json:"mediaType"`
			Digest    string `json:"digest"`
			Size      int64  `json:"size"`
		} `json:"layers"`
	}
	if json.Unmarshal(body, &m) != nil {
		return false
	}
	files := map[string]string{}
	create := map[string]any{"model": name, "stream": false}
	for _, l := range m.Layers {
		if !strings.HasPrefix(l.Digest, "sha256:") || len(l.Digest) != 71 {
			return false
		}
		kind := l.MediaType[strings.LastIndex(l.MediaType, ".")+1:]
		switch kind {
		case "model", "projector":
			req, _ := http.NewRequestWithContext(ctx, "HEAD", ollamaBase+"/api/blobs/"+l.Digest, nil)
			resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
			if err != nil {
				return false
			}
			resp.Body.Close()
			if resp.StatusCode != 200 {
				return false
			}
			if kind == "model" {
				if files["model.gguf"] != "" {
					return false
				}
				files["model.gguf"] = l.Digest
			} else {
				files["mmproj.gguf"] = l.Digest
			}
		case "template", "params", "system":
			if l.Size > 1<<20 {
				return false
			}
			st, b := hfFetch("/v2/"+repo+"/blobs/"+l.Digest, "")
			if st != 200 {
				return false
			}
			switch kind {
			case "template":
				create["template"] = string(b)
			case "system":
				create["system"] = string(b)
			default:
				var params map[string]any
				if json.Unmarshal(b, &params) != nil {
					return false
				}
				create["parameters"] = params
			}
		}
	}
	if files["model.gguf"] == "" {
		return false
	}
	create["files"] = files
	b, _ := json.Marshal(create)
	req, err := http.NewRequestWithContext(ctx, "POST", ollamaBase+"/api/create", bytes.NewReader(b))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode == 200 && bytes.Contains(out, []byte(`"success"`)) && !bytes.Contains(out, []byte(`"error"`))
}
