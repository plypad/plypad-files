// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func olItem(href, title, badges, desc, loads, tags string) string {
	s := `<li  class="border-t-[0.5px] border-line first:border-t-0">
  <a href="/` + href + `" class="group grid grid-cols-1 gap-x-4 px-4 py-6">
    <div class="flex min-w-0 items-baseline gap-2.5">
      <h2 class="min-w-0 truncate" title="` + title + `"><span >` + title + `</span></h2>
      <span class="flex-none" title="Updated December 2, 2026">5d</span>
    </div>
    <div class="order-last mt-3 flex">`
	for _, b := range strings.Fields(badges) {
		s += `<span  class="inline-flex items-center rounded-md bg-indigo-50 px-2">` + b + `</span>`
	}
	s += `</div>
    <p class="mt-1 line-clamp-2">` + desc + `</p><div class="mt-3 flex">`
	if loads != "" {
		s += `<span class="inline-flex" title="` + loads + ` downloads"><svg class="flex-none"></svg><span >8.7M</span></span>`
	}
	if tags != "" {
		s += `<span class="inline-flex"><svg></svg><span >` + tags + ` tags</span></span>`
	}
	return s + `</div></a></li>`
}

func olSearchPage(count, more string, items ...string) string {
	return `<html><body><nav><ul><li><a href="/download">Download</a></li><li><a href="/signin">Sign in</a><div class="menu">
<h2 class="sr-only">Filters</h2></div><div id="searchresults">
<div hidden data-result-count="` + count + `" data-has-more="` + more + `"></div><ul role="list">` + strings.Join(items, "\n") + `</ul></div></body></html>`
}

func olTagRow(id, tag, details string) string {
	return `<div class="group px-4 py-3">
<a href="/` + id + `:` + tag + `" class="md:hidden flex flex-col"><span class="group-hover:underline">` + tag + `</span>
<span><span class="font-mono">` + details + `<span class="hidden sm:inline">Text input &bull; 1 year ago</span></span></a>
<div class="hidden md:flex"><a href="/` + id + `:` + tag + `" class="group-hover:underline">` + tag + `</a><input class="command hidden" value="` + tag + `" /></div></div>`
}

func olTagsPage(desc, badges string, rows ...string) string {
	s := `<html><head><meta name="description" content="` + desc + `"></head><body><a href="/library">Models</a>`
	for _, b := range strings.Fields(badges) {
		s += `<span class="inline-flex items-center rounded-md bg-indigo-50">` + b + `</span>`
	}
	return s + strings.Join(rows, "\n") + `</body></html>`
}

func olServe(t *testing.T) *[]string {
	t.Helper()
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mark := ""
		if r.Header.Get("HX-Request") != "" {
			mark = " hx"
		}
		asked = append(asked, r.URL.RequestURI()+mark)
		q := r.URL.Query()
		switch {
		case r.URL.Path == "/search" && q.Get("q") == "nothing":
			w.Write([]byte(olSearchPage("0", "false")))
		case r.URL.Path == "/search" && q.Get("q") == "changed":
			w.Write([]byte(`<html><div data-result-count="20" data-has-more="true"></div><section>new layout</section></html>`))
		case r.URL.Path == "/search" && q.Get("q") == "down":
			w.WriteHeader(502)
		case r.URL.Path == "/search" && q.Get("page") == "2":
			w.Write([]byte(olSearchPage("1", "false", olItem("library/codeqwen", "codeqwen", "7b", "Code model", "1,000", "30"))))
		case r.URL.Path == "/search":
			w.Write([]byte(olSearchPage("5", "true",
				olItem("library/qwen3", "qwen3", "tools thinking 0.6b 4b 8b", "Qwen3 is Alibaba&#39;s model.", "8,653,443", "58"),
				olItem("library/glm-5.3", "glm-5.3", "tools thinking cloud", "Cloud model", "", ""),
				olItem("library/nomic-embed-text", "nomic-embed-text", "embedding", "Embeddings", "100,442,387", "3"),
				olItem("MedAIBase/MedGemma1.5", "MedGemma1.5", "4b", "Medical", "6,602", "5"),
				olItem("library/qwen4", "qwen4", "vision tools cloud 35b", "Both local and cloud", "703,073", "7"))))
		case r.URL.Path == "/library/qwen3/tags":
			w.Write([]byte(olTagsPage("Qwen3 is the latest &amp; greatest.", "tools thinking 4b 8b",
				olTagRow("library/qwen3", "latest", "500a1f067a9f</span> &bull; 5.2GB &bull; 40K context window &bull;"),
				olTagRow("library/qwen3", "0.6b", "7df6b6e09427</span> &bull; 523MB &bull; 40K context window &bull;"),
				olTagRow("library/qwen3", "4b", "359d7dd4bcda</span> &bull; 2.5GB &bull; 256K context window &bull;"),
				olTagRow("library/qwen3", "8b", "500a1f067a9f</span> &bull; 5.2GB &bull; 40K context window &bull;"),
				olTagRow("library/qwen3", "32b", "030ee887880f</span> &bull; 20GB &bull; 40K context window &bull;"),
				olTagRow("library/qwen3", "235b", "a0b1c2d3e4f5</span> &bull; 142GB &bull; 40K context window &bull;"),
				olTagRow("library/qwen3", "4b-q4_K_M", "359d7dd4bcda</span> &bull; 2.5GB &bull; 256K context window &bull;"),
				olTagRow("library/qwen3", "8b-mlx-bf16", "b0b1c2d3e4f5</span> &bull; 16GB - 17GB &bull; 40K context window &bull;"),
				olTagRow("library/qwen3", "cloud", "13055f1621ef</span> &bull; High Usage &bull; 1M context window &bull;"))))
		case r.URL.Path == "/library/nomic-embed-text/tags":
			w.Write([]byte(olTagsPage("Embeddings", "embedding", olTagRow("library/nomic-embed-text", "latest", "0a109f422b47</span> &bull; 274MB &bull; 2K context window &bull;"))))
		case r.URL.Path == "/MedAIBase/MedGemma1.5/tags":
			w.Write([]byte(olTagsPage("Medical", "4b", olTagRow("MedAIBase/MedGemma1.5", "4b", "f63a34b07cb0</span> &bull; 7.8GB &bull; 128K context window &bull;"))))
		case r.URL.Path == "/library/changed/tags":
			w.Write([]byte(`<html>new layout without links</html>`))
		default:
			w.WriteHeader(404)
		}
	}))
	old := olBase
	olBase = srv.URL
	olMu.Lock()
	olAnswers = map[string]olAnswer{}
	olMu.Unlock()
	t.Cleanup(func() { srv.Close(); olBase = old })
	return &asked
}

func olAsk(t *testing.T, query string) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	handleLibrary(rec, httptest.NewRequest("GET", "/api/chat/library?"+query, nil))
	var out map[string]any
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("%s: status %d body %s", query, rec.Code, rec.Body.String())
	}
	return out
}

func TestLibrarySearch(t *testing.T) {
	asked := olServe(t)
	out := olAsk(t, "q=qwen&kind=all")
	res := out["results"].([]any)
	if len(res) != 5 || out["more"] != true {
		t.Fatalf("results %d more %v: %v", len(res), out["more"], out)
	}
	get := func(i int) map[string]any { return res[i].(map[string]any) }
	q3 := get(0)
	if q3["id"] != "qwen3" || q3["desc"] != "Qwen3 is Alibaba's model." || q3["downloads"].(float64) != 8653443 || q3["variants"].(float64) != 58 ||
		q3["updated"] != "December 2, 2026" || len(q3["caps"].([]any)) != 2 || len(q3["sizes"].([]any)) != 3 || q3["bad"] != nil {
		t.Errorf("qwen3: %v", q3)
	}
	if get(1)["bad"] != olBadCloud {
		t.Errorf("cloud-only model is not marked: %v", get(1))
	}
	if get(2)["bad"] != olBadEmbed {
		t.Errorf("embedding model is not marked: %v", get(2))
	}
	if get(3)["id"] != "MedAIBase/MedGemma1.5" || get(3)["bad"] != nil {
		t.Errorf("a user's model: %v", get(3))
	}
	if get(4)["bad"] != nil {
		t.Errorf("model with local and cloud variants marked: %v", get(4))
	}
	for _, r := range res {
		if id := r.(map[string]any)["id"]; id == "download" || id == "signin" {
			t.Errorf("navigation taken for a model: %v", id)
		}
	}

	out = olAsk(t, "q=qwen&kind=all&page=2")
	if r := out["results"].([]any); len(r) != 1 || out["more"] != false || out["page"].(float64) != 2 {
		t.Errorf("page 2: %v", out)
	}
	if last := (*asked)[len(*asked)-1]; !strings.HasSuffix(last, " hx") || !strings.Contains(last, "page=2") {
		t.Errorf("page 2 asked as %q", last)
	}

	*asked = nil
	olAsk(t, "q=abc&kind=tools&sort=newest")
	olAsk(t, "q=abc")
	u0, _ := url.Parse((*asked)[0])
	u1, _ := url.Parse((*asked)[1])
	if u0.Query().Get("c") != "tools" || u0.Query().Get("o") != "newest" || u0.Query().Get("s") != "" {
		t.Errorf("tools/newest asked as %q", (*asked)[0])
	}
	if u1.Query().Get("c") != "local" || u1.Query().Get("o") != "" {
		t.Errorf("default asked as %q", (*asked)[1])
	}

	n := len(*asked)
	olAsk(t, "q=abc")
	if len(*asked) != n {
		t.Errorf("a remembered answer was asked again")
	}

	if out := olAsk(t, "q=nothing&kind=all"); out["error"] != nil || len(out["results"].([]any)) != 0 {
		t.Errorf("nothing found must be an empty list: %v", out)
	}
	if out := olAsk(t, "q=changed&kind=all"); out["error"] != olUnreadMsg {
		t.Errorf("changed layout: %v", out)
	}
	if out := olAsk(t, "q=down&kind=all"); out["error"] != olDownMsg {
		t.Errorf("site down: %v", out)
	}
	if out := olAsk(t, "q="+strings.Repeat("a", 101)); out["error"] == nil {
		t.Errorf("an overlong search was sent")
	}
}

func TestLibraryFitsBucket(t *testing.T) {
	for _, c := range []struct {
		ram, vram float64
		want      string
	}{{16, 8, "16"}, {8, 0, "8"}, {32, 24, "64"}, {64, 0, "64"}, {48, 0, "32"}, {128, 48, ""}, {0, 0, ""}} {
		if got := olFitsBucket(c.ram, c.vram); got != c.want {
			t.Errorf("ram %v vram %v: %q, want %q", c.ram, c.vram, got, c.want)
		}
	}
}

func TestLibraryModel(t *testing.T) {
	asked := olServe(t)
	out := olAsk(t, "model=qwen3")
	if out["model"] != "qwen3" || out["desc"] != "Qwen3 is the latest & greatest." || !strings.HasSuffix(out["link"].(string), "/library/qwen3") || out["note"] != nil {
		t.Fatalf("model: %v", out)
	}
	vars := out["variants"].([]any)
	if len(vars) != 9 {
		t.Fatalf("variants %d: %v", len(vars), vars)
	}
	by := map[string]map[string]any{}
	for _, v := range vars {
		m := v.(map[string]any)
		by[m["tag"].(string)] = m
	}
	if v := by["4b"]; v["name"] != "qwen3:4b" || v["size"].(float64) != 2.5e9 || v["context"] != "256K" || v["input"] != "Text" || v["fit"] == nil || v["bad"] != nil {
		t.Errorf("4b: %v", v)
	}
	if v := by["0.6b"]; v["size"].(float64) != 523e6 {
		t.Errorf("0.6b: %v", v)
	}
	if v := by["4b-q4_K_M"]; v["name"] != "qwen3:4b-q4_k_m" {
		t.Errorf("name must be lower case: %v", v)
	}
	if v := by["8b-mlx-bf16"]; v["bad"] != olBadApple || v["size"].(float64) != 17e9 || v["fit"] != nil {
		t.Errorf("mlx: %v", v)
	}
	if v := by["cloud"]; v["bad"] != olBadCloud || v["size"].(float64) != 0 {
		t.Errorf("cloud: %v", v)
	}
	ram, vram := float64(sysRAM())/1e9, float64(sysVRAM())/1e9
	best := ""
	for tag, v := range by {
		if v["bad"] != nil {
			continue
		}
		if want := fitFor(v["size"].(float64)/1e9, ram, vram); v["fit"] != want {
			t.Errorf("%s: fit %v, want %v", tag, v["fit"], want)
		}
		if v["best"] == true {
			if best != "" {
				t.Errorf("two variants marked best: %s and %s", best, tag)
			}
			best = tag
		}
	}
	if best == "latest" || strings.Contains(best, "q4") {
		t.Errorf("best is %s: a plain variant must be preferred", best)
	}
	if best != "" {
		for tag, v := range by {
			if tag == "latest" || tag == "4b-q4_K_M" {
				continue
			}
			if v["bad"] == nil && v["fit"] == "gpu" && v["size"].(float64) > by[best]["size"].(float64) {
				t.Errorf("best is %s but %s is larger and fits too", best, tag)
			}
		}
	}

	for _, q := range []string{"qwen3:8B", "https://ollama.com/library/qwen3:8b", "ollama.com/library/qwen3:8b?x=1"} {
		out = olAsk(t, "model="+url.QueryEscape(q))
		n := 0
		for _, v := range out["variants"].([]any) {
			if m := v.(map[string]any); m["picked"] == true {
				n++
				if m["tag"] != "8b" {
					t.Errorf("%s picked %v", q, m["tag"])
				}
			}
		}
		if n != 1 || out["note"] != nil {
			t.Errorf("%s: picked %d note %v", q, n, out["note"])
		}
	}
	if out = olAsk(t, "model=qwen3:99b"); out["note"] == nil || len(out["variants"].([]any)) != 9 {
		t.Errorf("unknown variant: %v", out["note"])
	}
	if out = olAsk(t, "model="+url.QueryEscape("https://ollama.com/library/qwen3/tags")); out["model"] != "qwen3" {
		t.Errorf("tags link: %v", out)
	}

	out = olAsk(t, "model=nomic-embed-text")
	if v := out["variants"].([]any)[0].(map[string]any); v["bad"] != olBadEmbed {
		t.Errorf("embedding variant: %v", v)
	}
	out = olAsk(t, "model="+url.QueryEscape("MedAIBase/MedGemma1.5"))
	if v := out["variants"].([]any)[0].(map[string]any); out["model"] != "medaibase/medgemma1.5" || v["name"] != "medaibase/medgemma1.5:4b" || v["size"].(float64) != 7.8e9 {
		t.Errorf("a user's model: %v", out)
	}
	if out = olAsk(t, "model=nosuchmodel"); out["error"] == nil || !strings.Contains(out["error"].(string), "no model called") {
		t.Errorf("missing model: %v", out)
	}
	if out = olAsk(t, "model=changed"); out["error"] != olUnreadMsg {
		t.Errorf("changed layout: %v", out)
	}

	*asked = nil
	for _, q := range []string{"../../etc", "a/b/c", "qwen3/../x", "x y", "a:b:c", "qwen3:" + strings.Repeat("t", 61), "%2e%2e/x", "a?b", "//evil.example/x"} {
		if out = olAsk(t, "model="+url.QueryEscape(q)); out["error"] == nil {
			t.Errorf("%q was accepted: %v", q, out)
		}
	}
	for _, a := range *asked {
		if !strings.HasSuffix(strings.TrimSuffix(a, " hx"), "/tags") || strings.Contains(a, "..") {
			t.Errorf("asked the site for %q", a)
		}
	}
}
