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
	"time"
)

func TestNormalizeModelName(t *testing.T) {
	for in, want := range map[string]string{
		"  Qwen3:8B ":                                                    "qwen3:8b",
		"hf.co/Author/Repo-GGUF:Q4_K_M":                                  "hf.co/author/repo-gguf:q4_k_m",
		"https://huggingface.co/Author/Repo-GGUF":                        "hf.co/author/repo-gguf",
		"https://huggingface.co/Author/Repo-GGUF/tree/main":              "hf.co/author/repo-gguf",
		"huggingface.co/Author/Repo-GGUF/blob/main/x.gguf?download=true": "hf.co/author/repo-gguf",
		"http://www.huggingface.co/Author/Repo-GGUF:IQ3_M":               "hf.co/author/repo-gguf:iq3_m",
		"someone/tool:latest":                                            "someone/tool:latest",
	} {
		if got := normalizeModelName(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
		if got := normalizeModelName(in); modelNameProblem(got) != "" {
			t.Errorf("%q -> %q is refused as a name: %s", in, got, modelNameProblem(got))
		}
	}
}

// fakeHF starts a test Hugging Face server.
func fakeHF(t *testing.T) (asked *[]string) {
	t.Helper()
	var paths []string
	manifest := func(size int64) string {
		b, _ := json.Marshal(map[string]any{"config": map[string]any{"size": 500}, "layers": []map[string]any{{"size": size}, {"size": 100}}})
		return string(b)
	}
	sizes := map[string]int64{"q4_k_m": 2000000000, "q8_0": 3400000000, "iq3_m": 1600000000, "f16": 6400000000, "latest": 2000000000}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path+"?"+r.URL.RawQuery)
		p := strings.ToLower(r.URL.Path)
		switch {
		case strings.HasPrefix(p, "/v2/author/model-gguf/manifests/"):
			if sz, ok := sizes[strings.TrimPrefix(p, "/v2/author/model-gguf/manifests/")]; ok {
				w.Write([]byte(manifest(sz)))
				return
			}
			w.WriteHeader(400)
			w.Write([]byte(`{"error":"The specified tag is not a valid quantization scheme."}`))
		case p == "/v2/other/second-gguf/manifests/latest" || p == "/v2/other/weights-gguf/manifests/latest" || p == "/v2/third/weights-gguf/manifests/latest" || p == "/v2/other/adapter-gguf/manifests/latest":
			w.Write([]byte(manifest(1000)))
		case strings.HasPrefix(p, "/v2/author/shards-gguf/") || strings.HasPrefix(p, "/v2/other/shards-too-gguf/"):
			w.WriteHeader(400)
			w.Write([]byte(`{"error":"This repository only contains sharded GGUF files."}`))
		case strings.HasPrefix(p, "/v2/"):
			w.WriteHeader(401)
		case p == "/api/models/other/second-gguf" || p == "/api/models/other/weights-gguf" || p == "/api/models/third/weights-gguf":
			w.Write([]byte(`{"id":"x","siblings":[{"rfilename":"Thing-Q4_K_M.gguf"}]}`))
		case p == "/api/models/other/shards-too-gguf":
			w.Write([]byte(`{"id":"x","siblings":[{"rfilename":"Q4_K_M/Thing-Q4_K_M-00001-of-00002.gguf"}]}`))
		case p == "/api/models/other/adapter-gguf":
			w.Write([]byte(`{"id":"x","siblings":[{"rfilename":"Thing-LoRA-F16.gguf"},{"rfilename":"mmproj-BF16.gguf"}]}`))
		case p == "/api/models" && r.URL.Query().Get("search") == "adapters":
			w.Write([]byte(`[{"id":"Other/Adapter-GGUF","downloads":999,"likes":9},{"id":"Other/Second-GGUF","downloads":5,"likes":0}]`))
		case p == "/api/models/author/pictures-gguf":
			w.Write([]byte(`{"id":"Author/Pictures-GGUF","private":false,"gated":false,"pipeline_tag":"text-to-image","siblings":[{"rfilename":"Pictures-Q4_K_M.gguf","size":4000000000}]}`))
		case p == "/api/models/author/embed-gguf":
			w.Write([]byte(`{"id":"Author/Embed-GGUF","private":false,"gated":false,"pipeline_tag":"some-new-kind","siblings":[{"rfilename":"Embed-Q4_K_M.gguf","size":4000000000}]}`))
		case p == "/api/models" && r.URL.Query().Get("search") == "pictures":
			w.Write([]byte(`[{"id":"Author/Pictures-GGUF","downloads":999,"likes":9,"pipeline_tag":"text-to-image"},{"id":"Other/Second-GGUF","downloads":5,"likes":0,"pipeline_tag":"text-generation"}]`))
		case p == "/api/models/author/limited":
			w.Header().Set("Retry-After", "40")
			w.WriteHeader(429)
		case p == "/api/models/author/tuned-gguf":
			w.Write([]byte(`{"id":"Author/Tuned-GGUF","private":false,"gated":false,"tags":["base_model:quantized:Author/Weights"],"siblings":[{"rfilename":"Tuned-LoRA-F16.gguf","size":9},{"rfilename":"Q4/Tuned-Q4_K_M-00001-of-00002.gguf","size":9}]}`))
		case p == "/api/models" && r.URL.Query().Get("search") == "plain only":
			if r.URL.Query().Get("filter") == "gguf" {
				w.Write([]byte(`[]`))
			} else {
				w.Write([]byte(`[{"id":"Author/Weights","downloads":50,"likes":3},{"id":"Author/Gated","downloads":40,"likes":1,"gated":"manual"}]`))
			}
		case p == "/api/models/author/shards-gguf":
			w.Write([]byte(`{"id":"Author/Shards-GGUF","private":false,"gated":false,"siblings":[
				{"rfilename":"Q4_K_M/Shards-Q4_K_M-00001-of-00002.gguf","size":9},{"rfilename":"Q4_K_M/Shards-Q4_K_M-00002-of-00002.gguf","size":9}]}`))
		case p == "/api/models" && r.URL.Query().Get("search") == "Shards":
			w.Write([]byte(`[{"id":"Author/Shards-GGUF","downloads":999,"likes":9},{"id":"Other/Shards-Too-GGUF","downloads":500,"likes":1},{"id":"Other/Second-GGUF","downloads":5,"likes":0}]`))
		case p == "/api/models/author/model-gguf":
			w.Write([]byte(`{"id":"Author/Model-GGUF","private":false,"gated":false,"tags":["gguf","license:apache-2.0"],"siblings":[
				{"rfilename":"README.md","size":10},{"rfilename":"Model-Q4_K_M.gguf","size":2000000000},{"rfilename":"Model-Q8_0.gguf","size":3400000000},
				{"rfilename":"Model-IQ3_M.gguf","size":1600000000},{"rfilename":"Model-f16.gguf","size":6400000000},
				{"rfilename":"Model-Q4_K_L.gguf","size":2100000000},
				{"rfilename":"mmproj-F16.gguf","size":900000000},{"rfilename":"Model.imatrix.gguf","size":5},
				{"rfilename":"BF16/Model-BF16-00001-of-00002.gguf","size":9},{"rfilename":"Model-Q2_K-00001-of-00002.gguf","size":9}]}`))
		case p == "/api/models/author/gated":
			w.Write([]byte(`{"id":"Author/Gated","private":false,"gated":"manual","siblings":[{"rfilename":"x-Q4_K_M.gguf","size":1}]}`))
		case p == "/api/models/author/weights":
			w.Write([]byte(`{"id":"Author/Weights","private":false,"gated":false,"siblings":[{"rfilename":"model.safetensors","size":1}]}`))
		case p == "/api/models/author/orphan":
			w.Write([]byte(`{"id":"Author/Orphan","private":false,"gated":false,"siblings":[{"rfilename":"model.safetensors","size":1}]}`))
		case p == "/api/models" && strings.Contains(r.URL.RawQuery, "base_model%3Aquantized%3AAuthor%2FWeights"):
			w.Write([]byte(`[{"id":"Other/Weights-GGUF","downloads":70,"likes":2},{"id":"Third/Weights-GGUF","downloads":3,"likes":0}]`))
		case p == "/api/models" && (r.URL.Query().Get("search") == "nothing here" || r.URL.Query().Get("search") == "Orphan" || strings.Contains(r.URL.RawQuery, "base_model")):
			w.Write([]byte(`[]`))
		case p == "/api/models":
			w.Write([]byte(`[{"id":"Author/Model-GGUF","downloads":900,"likes":7},{"id":"Author/Gated","downloads":800,"likes":1,"gated":"auto"},{"id":"Other/Second-GGUF","downloads":5,"likes":0}]`))
		default:
			w.WriteHeader(401)
		}
	}))
	old := hfBase
	hfBase = srv.URL
	forget := func() {
		hfMu.Lock()
		hfAnswers, hfLimitedUntil = map[string]hfAnswer{}, time.Time{}
		hfMu.Unlock()
	}
	forget()
	t.Cleanup(func() { hfBase = old; srv.Close(); forget() })
	return &paths
}

func hfAsk(q string) map[string]any {
	rec := httptest.NewRecorder()
	handleHF(rec, httptest.NewRequest("GET", "/api/chat/hf?q="+url.QueryEscape(q), nil))
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

func TestHFSizeOfAModel(t *testing.T) {
	fakeHF(t)
	if size, st := registrySize("hf.co/author/model-gguf:q8_0"); st != 200 || size != 3400000600 {
		t.Fatalf("size %d status %d", size, st)
	}
	if size, st := registrySize("hf.co/author/model-gguf"); st != 200 || size != 2000000600 {
		t.Fatalf("no quantization means the default one: size %d status %d", size, st)
	}
	if _, st := registrySize("hf.co/author/model-gguf:q4_k_l"); st != 404 {
		t.Fatalf("a quantization Hugging Face does not serve: status %d", st)
	}
	if _, st := registrySize("hf.co/nobody/nothing:q4_k_m"); st != 404 {
		t.Fatalf("an unknown repository: status %d", st)
	}
	if msg := notFoundMessage("hf.co/nobody/nothing:q4_k_m"); !strings.Contains(msg, "Hugging Face") {
		t.Fatalf("message: %s", msg)
	}
}

// hfRows splits the listed files into installable names and "label: reason" rows.
func hfRows(t *testing.T, out map[string]any) (good, bad []string) {
	t.Helper()
	files, _ := out["files"].([]any)
	for _, f := range files {
		m := f.(map[string]any)
		if why, _ := m["bad"].(string); why != "" {
			if m["name"] != nil || m["installed"] == true {
				t.Fatalf("something that cannot be installed has a name to install: %v", m)
			}
			bad = append(bad, m["quant"].(string)+": "+why)
			continue
		}
		if len(bad) > 0 {
			t.Fatalf("what can be installed must come first: %v", files)
		}
		if m["size"].(float64) < 1e9 || m["fit"] == nil {
			t.Fatalf("file without size or fit: %v", m)
		}
		good = append(good, m["name"].(string))
	}
	return good, bad
}

func hfIDs(out map[string]any, key string) (ids []string) {
	list, _ := out[key].([]any)
	for _, x := range list {
		m := x.(map[string]any)
		id := m["id"].(string)
		if why, _ := m["bad"].(string); why != "" {
			id += " [" + why + "]"
		}
		ids = append(ids, id)
	}
	return ids
}

func TestHFRepositoryListsEverythingAndMarksWhatCannotBeUsed(t *testing.T) {
	fakeHF(t)
	for _, q := range []string{"Author/Model-GGUF", "https://huggingface.co/Author/Model-GGUF/tree/main", "hf.co/author/model-gguf:Q4_K_M"} {
		out := hfAsk(q)
		if out["repo"] != "Author/Model-GGUF" || out["license"] != "apache-2.0" || out["note"] != nil || out["others"] != nil {
			t.Fatalf("%q: %v", q, out)
		}
		good, bad := hfRows(t, out)
		if got, want := strings.Join(good, " "), "hf.co/author/model-gguf:iq3_m hf.co/author/model-gguf:q4_k_m hf.co/author/model-gguf:q8_0 hf.co/author/model-gguf:f16"; got != want {
			t.Fatalf("%q: files %v", q, good)
		}
		want := []string{"Model.imatrix.gguf: " + hfBadAddOn, "BF16: " + hfBadSplit, "Q2_K: " + hfBadSplit, "mmproj-F16.gguf: " + hfBadAddOn, "Q4_K_L: " + hfBadUnserved}
		if strings.Join(bad, " | ") != strings.Join(want, " | ") {
			t.Fatalf("%q: marked %v", q, bad)
		}
	}
}

func TestHFRepositoriesThatCannotBeLookedInto(t *testing.T) {
	fakeHF(t)
	for q, part := range map[string]string{
		"Author/Gated":                       "signing in",
		"Author/Orphan":                      "No repository with a GGUF version",
		"Nobody/Nothing":                     "no public repository",
		"":                                   "Paste a link",
		"https://huggingface.co/justoneword": "does not look like a repository",
	} {
		out := hfAsk(q)
		if msg, _ := out["error"].(string); !strings.Contains(msg, part) || out["files"] != nil {
			t.Errorf("%q: %v", q, out)
		}
	}
}

func TestHFSearch(t *testing.T) {
	asked := fakeHF(t)
	out := hfAsk("small model")
	if got := strings.Join(hfIDs(out, "results"), " "); got != "Author/Model-GGUF Other/Second-GGUF" {
		t.Fatalf("results (the one that needs a sign-in is left out): %v", got)
	}
	searched := false
	for _, a := range *asked {
		if strings.Contains(a, "search=small+model") && strings.Contains(a, "filter=gguf") {
			searched = true
		}
	}
	if !searched {
		t.Fatalf("asked: %v", *asked)
	}
	if out := hfAsk("nothing here"); !strings.Contains(out["error"].(string), "Nothing found") {
		t.Fatalf("empty search: %v", out)
	}
}

func TestHFSearchShowsEverythingUsableFirstAndTheRestMarked(t *testing.T) {
	fakeHF(t)
	for q, want := range map[string]string{
		"Shards":   "Other/Second-GGUF | Author/Shards-GGUF [" + hfBadSplit + "] | Other/Shards-Too-GGUF [" + hfBadSplit + "]",
		"adapters": "Other/Second-GGUF | Other/Adapter-GGUF [" + hfBadNoModel + "]",
		"pictures": "Other/Second-GGUF | Author/Pictures-GGUF [Makes pictures from text - not a chat model]",
	} {
		if got := strings.Join(hfIDs(hfAsk(q), "results"), " | "); got != want {
			t.Errorf("%q: %v", q, got)
		}
	}
}

func TestHFOriginalModelOffersItsGGUFVersions(t *testing.T) {
	fakeHF(t)
	out := hfAsk("https://huggingface.co/Author/Weights")
	note, _ := out["note"].(string)
	if got := strings.Join(hfIDs(out, "results"), " "); got != "Other/Weights-GGUF Third/Weights-GGUF" || !strings.Contains(note, "original model") || out["error"] != nil {
		t.Fatalf("%v", out)
	}
}

func TestHFRepositoryWithNothingToInstallShowsItAndWhereToGo(t *testing.T) {
	fakeHF(t)
	out := hfAsk("Author/Shards-GGUF")
	good, bad := hfRows(t, out)
	note, _ := out["note"].(string)
	if len(good) != 0 || strings.Join(bad, " | ") != "Q4_K_M: "+hfBadSplit || !strings.Contains(note, "Nothing in") || !strings.Contains(note, "can be installed:") ||
		strings.Join(hfIDs(out, "others"), " ") != "Other/Second-GGUF" || out["error"] != nil {
		t.Fatalf("%v", out)
	}
	out = hfAsk("Author/Tuned-GGUF")
	good, bad = hfRows(t, out)
	if len(good) != 0 || strings.Join(bad, " | ") != "Tuned-LoRA-F16.gguf: "+hfBadAddOn+" | Q4_K_M: "+hfBadSplit ||
		strings.Join(hfIDs(out, "others"), " ") != "Other/Weights-GGUF Third/Weights-GGUF" {
		t.Fatalf("%v", out)
	}
}

func TestHFModelsThatAreNotForChatAreShownMarked(t *testing.T) {
	fakeHF(t)
	out := hfAsk("Author/Pictures-GGUF")
	good, bad := hfRows(t, out)
	note, _ := out["note"].(string)
	if len(good) != 0 || strings.Join(bad, " | ") != "Q4_K_M: Makes pictures from text - not a chat model" || !strings.Contains(note, "not a chat model") || out["others"] != nil {
		t.Fatalf("%v", out)
	}
	out = hfAsk("Author/Embed-GGUF")
	if _, bad = hfRows(t, out); strings.Join(bad, " | ") != `Q4_K_M: Is of the kind "some-new-kind" - not a chat model` {
		t.Fatalf("%v", out)
	}
}

func TestHFCandidates(t *testing.T) {
	names := func(cs []hfCand) (s []string) {
		for _, c := range cs {
			s = append(s, c.quant)
		}
		return s
	}
	rest := func(xs []hfExtra) (s []string) {
		for _, x := range xs {
			s = append(s, x.label+"="+x.why)
		}
		return s
	}
	cands, extras, has := hfCandidates([]hfSibling{
		{"Model-Q4_K_M.gguf", 20e9}, {"Model-IQ2_XS.gguf", 12e9}, {"Model-F16.gguf", 70e9},
		{"Model-P3-LoRA-r2-F16.gguf", 69e6}, {"mmproj-BF16.gguf", 9e8}, {"Model.imatrix.gguf", 5},
		{"MTP/mtp-Model-Q4_K.gguf", 1e9}, {"UD-Q5/Model-UD-Q5_K_M-00001-of-00002.gguf", 23e9}, {"UD-Q5/Model-UD-Q5_K_M-00002-of-00002.gguf", 11e9},
		{"Model-Q4_K_M-00001-of-00002.gguf", 9}, {"README.md", 1},
	})
	if strings.Join(names(cands), " ") != "Q4_K_M IQ2_XS F16" || !has {
		t.Fatalf("models: %v", names(cands))
	}
	want := "Model-P3-LoRA-r2-F16.gguf=" + hfBadAddOn + " mmproj-BF16.gguf=" + hfBadAddOn + " Model.imatrix.gguf=" + hfBadAddOn + " mtp-Model-Q4_K.gguf=" + hfBadAddOn + " Q5_K_M=" + hfBadSplit
	if strings.Join(rest(extras), " ") != want {
		t.Fatalf("the rest: %v", rest(extras))
	}
	for _, x := range extras {
		if x.label == "Q5_K_M" && x.size != 34e9 {
			t.Fatalf("a split model's size is the sum of its parts: %v", x.size)
		}
	}
	cands, extras, has = hfCandidates([]hfSibling{{"Model-P3-LoRA-r2-F16.gguf", 69e6}, {"mmproj-BF16.gguf", 9e8}, {"UD-Q4_K_M/Model-UD-Q4_K_M-00001-of-00002.gguf", 23e9}})
	if len(cands) != 0 || !has || len(extras) != 3 {
		t.Fatalf("an adapter was offered as a model: %v %v", names(cands), rest(extras))
	}
	cands, extras, _ = hfCandidates([]hfSibling{{"Model-BF16.gguf", 1.7e9}, {"Model-IQ2_XXS.gguf", 23e9}, {"Model-Q4_K_M.gguf", 38e9}})
	if strings.Join(names(cands), " ") != "IQ2_XXS Q4_K_M" || strings.Join(rest(extras), " ") != "BF16="+hfBadAddOn {
		t.Fatalf("%v %v", names(cands), rest(extras))
	}
	if cands, extras, has := hfCandidates([]hfSibling{{"model.safetensors", 1}}); len(cands) != 0 || len(extras) != 0 || has {
		t.Fatalf("%v %v %v", cands, extras, has)
	}
}

func TestHFTooManyRequestsIsSaidAndNothingMoreIsAsked(t *testing.T) {
	asked := fakeHF(t)
	out := hfAsk("Author/Limited")
	if msg, _ := out["error"].(string); !strings.Contains(msg, "reached the limit") || !strings.Contains(msg, "seconds") || strings.Contains(msg, "no public repository") {
		t.Fatalf("%v", out)
	}
	n := len(*asked)
	out = hfAsk("Author/Model-GGUF")
	if msg, _ := out["error"].(string); !strings.Contains(msg, "reached the limit") || len(*asked) != n {
		t.Fatalf("%v, requests %d -> %d", out, n, len(*asked))
	}
	if _, st := registrySize("hf.co/author/model-gguf:q8_0"); st != 0 {
		t.Fatalf("size while limited must be unknown, not not-found: %d", st)
	}
	hfMu.Lock()
	hfLimitedUntil = time.Now().Add(-time.Second)
	hfMu.Unlock()
	if out = hfAsk("Author/Model-GGUF"); out["repo"] != "Author/Model-GGUF" {
		t.Fatalf("after the wait: %v", out)
	}
}

func TestHFAnswersAreRemembered(t *testing.T) {
	asked := fakeHF(t)
	hfAsk("Author/Model-GGUF")
	n := len(*asked)
	if out := hfAsk("Author/Model-GGUF"); out["repo"] != "Author/Model-GGUF" || len(*asked) != n {
		t.Fatalf("the same lookup asked Hugging Face again: %d -> %d", n, len(*asked))
	}
}

func TestHFSearchSaysWhenAModelExistsButNotAsGGUF(t *testing.T) {
	fakeHF(t)
	out := hfAsk("plain only")
	note, _ := out["note"].(string)
	if got := strings.Join(hfIDs(out, "results"), " | "); got != "Author/Weights ["+hfBadNoGGUF+"]" || !strings.Contains(note, "none of them in GGUF form") || out["error"] != nil {
		t.Fatalf("%v", out)
	}
	if out := hfAsk("nothing here"); !strings.Contains(out["error"].(string), "Nothing found") {
		t.Fatalf("%v", out)
	}
}
