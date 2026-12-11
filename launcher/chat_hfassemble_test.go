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
	"time"
)

const (
	dModel = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	dProj  = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	dTmpl  = "sha256:3333333333333333333333333333333333333333333333333333333333333333"
	dPar   = "sha256:4444444444444444444444444444444444444444444444444444444444444444"
)

// assembleWorld starts test Hugging Face and Ollama servers for hfAssemble.
func assembleWorld(t *testing.T, haveBlobs bool) (created *map[string]any) {
	t.Helper()
	var got map[string]any
	hf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := strings.ToLower(r.URL.Path); {
		case p == "/v2/author/broken-gguf/manifests/q4_k_m":
			w.Write([]byte(`{"config":{"digest":"sha256:9999","size":600},"layers":[
				{"mediaType":"application/vnd.ollama.image.model","digest":"` + dModel + `","size":5000000000},
				{"mediaType":"application/vnd.ollama.image.template","digest":"` + dTmpl + `","size":20},
				{"mediaType":"application/vnd.ollama.image.projector","digest":"` + dProj + `","size":900000000},
				{"mediaType":"application/vnd.ollama.image.params","digest":"` + dPar + `","size":30}]}`))
		case p == "/v2/author/broken-gguf/blobs/"+dTmpl:
			w.Write([]byte("{{ .Prompt }}"))
		case p == "/v2/author/broken-gguf/blobs/"+dPar:
			w.Write([]byte(`{"stop":["<end>"]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/pull":
			w.Write([]byte(`{"status":"pulling manifest"}` + "\n" + `{"status":"pulling 1111","digest":"` + dModel + `","total":5000000000,"completed":5000000000}` + "\n" + `{"error":"file does not exist"}` + "\n"))
		case strings.HasPrefix(r.URL.Path, "/api/blobs/"):
			if !haveBlobs {
				w.WriteHeader(404)
			}
		case r.URL.Path == "/api/create":
			b, _ := io.ReadAll(r.Body)
			json.Unmarshal(b, &got)
			w.Write([]byte(`{"status":"success"}`))
		}
	}))
	oldHF, oldOllama, oldCfg := hfBase, ollamaBase, configDir
	hfBase, ollamaBase, configDir = hf.URL, ollama.URL, t.TempDir()
	hfMu.Lock()
	hfAnswers, hfLimitedUntil = map[string]hfAnswer{}, time.Time{}
	hfMu.Unlock()
	t.Cleanup(func() { hfBase, ollamaBase, configDir = oldHF, oldOllama, oldCfg; hf.Close(); ollama.Close() })
	return &got
}

func runPull(name string) *pullJob {
	ctx, cancel := context.WithCancel(context.Background())
	p := &pullJob{name: name, layers: map[string][2]int64{}, cancel: cancel}
	p.run(ctx)
	return p
}

func TestBrokenHuggingFaceRecordIsWorkedAround(t *testing.T) {
	created := assembleWorld(t, true)
	p := runPull("hf.co/author/broken-gguf:q4_k_m")
	if !p.done || p.errMsg != "" {
		t.Fatalf("the download must end well: %q", p.errMsg)
	}
	c := *created
	files, _ := c["files"].(map[string]any)
	if c["model"] != "hf.co/author/broken-gguf:q4_k_m" || files["model.gguf"] != dModel || files["mmproj.gguf"] != dProj || c["template"] != "{{ .Prompt }}" ||
		c["parameters"].(map[string]any)["stop"].([]any)[0] != "<end>" {
		t.Fatalf("created from: %v", c)
	}
}

func TestBrokenRecordWithMissingPartsStaysAnError(t *testing.T) {
	created := assembleWorld(t, false)
	p := runPull("hf.co/author/broken-gguf:q4_k_m")
	if p.errMsg == "" || !strings.Contains(p.errMsg, "could not deliver this model completely") || !strings.Contains(p.errMsg, "file does not exist") || strings.Contains(p.errMsg, "no public GGUF model") {
		t.Fatalf("message: %q", p.errMsg)
	}
	if *created != nil {
		t.Fatalf("a model was created from parts that are not there: %v", *created)
	}
}

func TestOllamaLibraryErrorsKeepTheirWording(t *testing.T) {
	assembleWorld(t, true)
	p := runPull("some-library-model:1b")
	if !strings.Contains(p.errMsg, "Ollama has no model called") {
		t.Fatalf("message: %q", p.errMsg)
	}
}
