// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

// Ollama catalogue search and model variant lookup.

import (
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var olBase = "https://ollama.com"

type olAnswer struct {
	at   time.Time
	body string
}

var (
	olMu      sync.Mutex
	olAnswers = map[string]olAnswer{}
)

const olRemember = 10 * time.Minute

// olFetch performs a cached GET of an ollama.com page; status 0 means unreachable.
func olFetch(path string, partial bool) (int, string) {
	key := path
	if partial {
		key = "hx " + path
	}
	olMu.Lock()
	if a, ok := olAnswers[key]; ok && time.Since(a.at) < olRemember {
		olMu.Unlock()
		return 200, a.body
	}
	olMu.Unlock()
	req, err := http.NewRequest("GET", olBase+path, nil)
	if err != nil {
		return 0, ""
	}
	if partial {
		req.Header.Set("HX-Request", "true")
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return 0, ""
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode == 200 {
		olMu.Lock()
		if len(olAnswers) > 300 {
			olAnswers = map[string]olAnswer{}
		}
		olAnswers[key] = olAnswer{time.Now(), string(raw)}
		olMu.Unlock()
	}
	return resp.StatusCode, string(raw)
}

var (
	olIDRe      = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,80}(/[a-zA-Z0-9][a-zA-Z0-9._-]{0,80})?$`)
	olTagRe     = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,60}$`)
	olHrefRe    = regexp.MustCompile(`<a\s+href="/([^"?#]+)"`)
	olBadgeRe   = regexp.MustCompile(`<span[^>]*rounded-md[^>]*>\s*([^<\s][^<]*?)\s*</span>`)
	olDescRe    = regexp.MustCompile(`(?s)<p[^>]*>(.*?)</p>`)
	olLoadsRe   = regexp.MustCompile(`title="([\d,]+) downloads"`)
	olTagsRe    = regexp.MustCompile(`>\s*(\d+) tags?\s*<`)
	olUpdatedRe = regexp.MustCompile(`title="Updated ([^"]+)"`)
	olCountRe   = regexp.MustCompile(`data-result-count="(\d+)"`)
	olMarkupRe  = regexp.MustCompile(`(?s)<[^>]*>`)
	olSpaceRe   = regexp.MustCompile(`\s+`)
	olSizeRe    = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*(KB|MB|GB|TB)\b`)
	olCtxRe     = regexp.MustCompile(`(\d+(?:\.\d+)?[KM]?) context`)
	olInputRe   = regexp.MustCompile(`([A-Z][A-Za-z, ]*?) input`)
	olDigestRe  = regexp.MustCompile(`\b[0-9a-f]{12}\b`)
	olPackRe    = regexp.MustCompile(`(^|[-_.])(q\d|i?q\d|fp?16|bf16|f32|qat|gguf)`)
	olMetaRe    = regexp.MustCompile(`<meta name="description" content="([^"]*)"`)
)

var olCaps = map[string]bool{"tools": true, "vision": true, "thinking": true, "embedding": true, "cloud": true, "audio": true, "decision": true}

const (
	olBadCloud  = "Runs on Ollama's servers, not on this PC"
	olBadEmbed  = "Not a chat model: it only turns text into numbers for search"
	olBadApple  = "For Apple computers only"
	olUnreadMsg = "The Ollama catalogue could not be read: its pages have changed. Open ollama.com/search, find the model there and type its exact name here, for example qwen3:8b."
	olDownMsg   = "The Ollama catalogue could not be reached. Check the internet connection of the PC."
)

func olText(s string) string {
	return strings.TrimSpace(olSpaceRe.ReplaceAllString(html.UnescapeString(olMarkupRe.ReplaceAllString(s, " ")), " "))
}

type olHit struct {
	ID        string   `json:"id"`
	Desc      string   `json:"desc"`
	Downloads int64    `json:"downloads"`
	Variants  int      `json:"variants"`
	Caps      []string `json:"caps"`
	Sizes     []string `json:"sizes"`
	Updated   string   `json:"updated"`
	Bad       string   `json:"bad,omitempty"`
}

// olParseSearch parses a search page; ok is false if results could not be read.
func olParseSearch(page string) (hits []olHit, more, ok bool) {
	hits = []olHit{}
	seen := map[string]bool{}
	for _, chunk := range strings.Split(page, "<li")[1:] {
		if end := strings.Index(chunk, "</li>"); end >= 0 {
			chunk = chunk[:end]
		}
		h2 := strings.Index(chunk, "<h2")
		if h2 < 0 {
			continue
		}
		links := olHrefRe.FindAllStringSubmatch(chunk[:h2], -1)
		if len(links) == 0 {
			continue
		}
		if at := olHrefRe.FindAllStringIndex(chunk[:h2], -1); strings.Contains(chunk[at[len(at)-1][1]:h2], "</a>") {
			continue
		}
		id := strings.TrimPrefix(links[len(links)-1][1], "library/")
		if !olIDRe.MatchString(id) || seen[id] {
			continue
		}
		seen[id] = true
		h := olHit{ID: id, Caps: []string{}, Sizes: []string{}}
		if m := olDescRe.FindStringSubmatch(chunk); m != nil {
			h.Desc = olText(m[1])
			if len(h.Desc) > 300 {
				h.Desc = h.Desc[:300]
			}
		}
		if m := olLoadsRe.FindStringSubmatch(chunk); m != nil {
			h.Downloads, _ = strconv.ParseInt(strings.ReplaceAll(m[1], ",", ""), 10, 64)
		}
		if m := olTagsRe.FindStringSubmatch(chunk); m != nil {
			h.Variants, _ = strconv.Atoi(m[1])
		}
		if m := olUpdatedRe.FindStringSubmatch(chunk); m != nil {
			h.Updated = html.UnescapeString(m[1])
		}
		for _, b := range olBadgeRe.FindAllStringSubmatch(chunk, -1) {
			if t := strings.ToLower(html.UnescapeString(b[1])); olCaps[t] {
				h.Caps = append(h.Caps, t)
			} else if len(t) <= 16 {
				h.Sizes = append(h.Sizes, t)
			}
		}
		h.Bad = olHitBad(h)
		hits = append(hits, h)
	}
	more = strings.Contains(page, `data-has-more="true"`)
	if len(hits) == 0 {
		m := olCountRe.FindStringSubmatch(page)
		return hits, false, m != nil && m[1] == "0"
	}
	return hits, more, true
}

func olHas(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func olHitBad(h olHit) string {
	switch {
	case olHas(h.Caps, "embedding"):
		return olBadEmbed
	case olHas(h.Caps, "cloud") && h.Variants == 0 && len(h.Sizes) == 0:
		return olBadCloud
	}
	return ""
}

type olVariant struct {
	Name      string `json:"name"`
	Tag       string `json:"tag"`
	Size      int64  `json:"size"`
	Fit       string `json:"fit,omitempty"`
	Context   string `json:"context,omitempty"`
	Input     string `json:"input,omitempty"`
	Installed bool   `json:"installed"`
	Best      bool   `json:"best,omitempty"`
	Picked    bool   `json:"picked,omitempty"`
	Bad       string `json:"bad,omitempty"`
}

// olParseTags parses the variants from a model's tags page.
func olParseTags(page, id string) (vars []olVariant, caps []string, desc string) {
	vars, caps = []olVariant{}, []string{}
	re := regexp.MustCompile(`(?i)<a\s+href="/(?:library/)?` + regexp.QuoteMeta(id) + `:([^"?#]+)"`)
	locs := re.FindAllStringSubmatchIndex(page, -1)
	if m := olMetaRe.FindStringSubmatch(page); m != nil {
		desc = html.UnescapeString(m[1])
	}
	head := page
	if len(locs) > 0 {
		head = page[:locs[0][0]]
	}
	for _, b := range olBadgeRe.FindAllStringSubmatch(head, -1) {
		if t := strings.ToLower(html.UnescapeString(b[1])); olCaps[t] && !olHas(caps, t) {
			caps = append(caps, t)
		}
	}
	seen := map[string]int{}
	for i, loc := range locs {
		tag := page[loc[2]:loc[3]]
		if !olTagRe.MatchString(tag) {
			continue
		}
		end := len(page)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		if end-loc[1] > 8000 {
			end = loc[1] + 8000
		}
		text := olText(page[loc[1]:end])
		key := strings.ToLower(tag)
		at, known := seen[key]
		if !known {
			at = len(vars)
			seen[key] = at
			vars = append(vars, olVariant{Name: strings.ToLower(id) + ":" + key, Tag: tag})
		}
		v := &vars[at]
		if v.Size == 0 && olDigestRe.MatchString(text) {
			for _, m := range olSizeRe.FindAllStringSubmatch(text, -1) {
				n, _ := strconv.ParseFloat(m[1], 64)
				switch m[2] {
				case "KB":
					n *= 1e3
				case "MB":
					n *= 1e6
				case "GB":
					n *= 1e9
				case "TB":
					n *= 1e12
				}
				if int64(n) > v.Size {
					v.Size = int64(n)
				}
			}
			if m := olCtxRe.FindStringSubmatch(text); m != nil && v.Context == "" {
				v.Context = m[1]
			}
			if m := olInputRe.FindStringSubmatch(text); m != nil && v.Input == "" {
				v.Input = strings.TrimSpace(m[1])
			}
		}
	}
	return vars, caps, desc
}

// olFitsBucket returns the catalogue size filter for the largest model this PC can run.
func olFitsBucket(ramGB, vramGB float64) string {
	if ramGB <= 0 {
		return ""
	}
	max := (vramGB + ramGB*0.6 - 0.8) / 1.15
	for _, b := range []float64{8, 16, 32, 64} {
		if max <= b {
			return strconv.Itoa(int(b))
		}
	}
	return ""
}

// GET /api/chat/library: searches the catalogue or lists the variants of one model.
func handleLibrary(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if model := strings.TrimSpace(q.Get("model")); model != "" {
		olModel(w, model)
		return
	}
	words := strings.TrimSpace(q.Get("q"))
	if len(words) > 100 {
		writeJSON(w, 200, map[string]any{"error": "That is too long for a search. Type a model name or a couple of words."})
		return
	}
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 || page > 200 {
		page = 1
	}
	v := url.Values{}
	if words != "" {
		v.Set("q", words)
	}
	switch kind := q.Get("kind"); kind {
	case "tools", "vision", "thinking":
		v.Set("c", kind)
	case "all":
	default:
		v.Set("c", "local")
		if s := olFitsBucket(float64(sysRAM())/1e9, float64(sysVRAM())/1e9); s != "" {
			v.Set("s", s)
		}
	}
	if q.Get("sort") == "newest" {
		v.Set("o", "newest")
	}
	if page > 1 {
		v.Set("page", strconv.Itoa(page))
	}
	path := "/search"
	if enc := v.Encode(); enc != "" {
		path += "?" + enc
	}
	st, body := olFetch(path, page > 1)
	if st != 200 {
		writeJSON(w, 200, map[string]any{"error": olDownMsg})
		return
	}
	hits, more, ok := olParseSearch(body)
	if !ok {
		writeJSON(w, 200, map[string]any{"error": olUnreadMsg})
		return
	}
	writeJSON(w, 200, map[string]any{"results": hits, "more": more, "page": page})
}

func olModel(w http.ResponseWriter, asked string) {
	s := strings.TrimSpace(asked)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	s = strings.TrimPrefix(strings.TrimPrefix(s, "www."), "ollama.com/")
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSuffix(strings.Trim(s, "/"), "/tags")
	s = strings.TrimPrefix(s, "library/")
	id, tag := s, ""
	if i := strings.LastIndex(s, ":"); i >= 0 {
		id, tag = s[:i], strings.ToLower(s[i+1:])
	}
	if !olIDRe.MatchString(id) || (tag != "" && !olTagRe.MatchString(tag)) {
		writeJSON(w, 200, map[string]any{"error": "That does not look like a model name. Example: qwen3:8b"})
		return
	}
	path := "/library/" + id
	if strings.Contains(id, "/") {
		path = "/" + id
	}
	st, body := olFetch(path+"/tags", false)
	switch {
	case st == 404:
		writeJSON(w, 200, map[string]any{"error": "The Ollama catalogue has no model called \"" + id + "\". Search by a part of its name to see what exists."})
		return
	case st != 200:
		writeJSON(w, 200, map[string]any{"error": olDownMsg})
		return
	}
	vars, caps, desc := olParseTags(body, id)
	if len(vars) == 0 {
		writeJSON(w, 200, map[string]any{"error": olUnreadMsg})
		return
	}
	installed := map[string]bool{}
	for _, m := range listInstalled() {
		installed[strings.ToLower(m.Name)] = true
	}
	ram, vram := float64(sysRAM())/1e9, float64(sysVRAM())/1e9
	embed := olHas(caps, "embedding")
	best, spare, found := -1, -1, tag == ""
	for i := range vars {
		v := &vars[i]
		low := strings.ToLower(v.Tag)
		switch {
		case embed:
			v.Bad = olBadEmbed
		case isCloudName(v.Name):
			v.Bad = olBadCloud
		case strings.Contains(low, "mlx"):
			v.Bad = olBadApple
		}
		v.Installed = installed[v.Name]
		if v.Bad == "" && v.Size > 0 {
			v.Fit = fitFor(float64(v.Size)/1e9, ram, vram)
			if v.Fit == "gpu" {
				plain := low != "latest" && !olPackRe.MatchString(low)
				switch {
				case plain && (best < 0 || v.Size > vars[best].Size):
					best = i
				case !plain && (spare < 0 || v.Size > vars[spare].Size):
					spare = i
				}
			}
		}
		if tag != "" && low == tag {
			v.Picked, found = true, true
		}
	}
	if best < 0 {
		best = spare
	}
	if best >= 0 {
		vars[best].Best = true
	}
	out := map[string]any{"model": strings.ToLower(id), "link": olBase + path, "desc": desc, "caps": caps, "variants": vars}
	if !found {
		out["note"] = fmt.Sprintf("\"%s\" has no variant called \"%s\". These are the variants it has:", id, tag)
	}
	writeJSON(w, 200, out)
}
