// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// healSetup creates a models folder, a fake Ollama server and a counting restart hook.
func healSetup(t *testing.T, manifests []string, served, afterRestart string, flag bool) (restarts *int) {
	t.Helper()
	dir := t.TempDir()
	for _, m := range manifests {
		p := filepath.Join(dir, "manifests", filepath.FromSlash(m))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("{}"), 0o644)
	}
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n > 0 {
			w.Write([]byte(afterRestart))
		} else {
			w.Write([]byte(served))
		}
	}))
	oldBase, oldCfg, oldDir, oldRestart := ollamaBase, configDir, servedModelsDir, restartOllama
	ollamaBase, configDir = srv.URL, t.TempDir()
	servedModelsDir = func() string { return dir }
	restartOllama = func() { n++ }
	healMu.Lock()
	healTried = ""
	healMu.Unlock()
	if flag {
		os.WriteFile(modelsDirFlag(), []byte(dir), 0o600)
	}
	t.Cleanup(func() {
		ollamaBase, configDir, servedModelsDir, restartOllama = oldBase, oldCfg, oldDir, oldRestart
		srv.Close()
	})
	return &n
}

const (
	mA    = "registry.ollama.ai/library/qwen3/4b"
	mB    = "registry.ollama.ai/someone/tool/latest"
	mC    = "hf.co/author/Model-GGUF/Q4_K_M"
	tagsA = `{"models":[{"name":"qwen3:4b"},{"name":"someone/tool:latest"},{"name":"hf.co/author/Model-GGUF:Q4_K_M"}]}`
	none  = `{"models":[]}`
)

func TestManifestNamesAreOllamaNames(t *testing.T) {
	healSetup(t, []string{mA, mB, mC, "registry.ollama.ai/library/stray"}, none, none, true)
	got := manifestNames(servedModelsDir())
	want := []string{"hf.co/author/Model-GGUF:Q4_K_M", "qwen3:4b", "someone/tool:latest"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestHealRestartsWhenTheServerLooksElsewhere(t *testing.T) {
	n := healSetup(t, []string{mA, mB, mC}, none, tagsA, true)
	if !healModelsDir() || *n != 1 {
		t.Fatalf("expected one restart, got %d", *n)
	}
	if healModelsDir() || *n != 1 {
		t.Fatalf("models are back: no further restart, got %d", *n)
	}
}

func TestHealLeavesAMatchingServerAlone(t *testing.T) {
	n := healSetup(t, []string{mA, mB, mC}, tagsA, tagsA, true)
	if healModelsDir() || *n != 0 {
		t.Fatalf("restarts: %d", *n)
	}
}

func TestHealOnlyWhenTheFolderWasChosenHere(t *testing.T) {
	n := healSetup(t, []string{mA}, none, tagsA, false)
	if healModelsDir() || *n != 0 {
		t.Fatalf("restarts: %d", *n)
	}
}

func TestHealNothingInstalledNothingToDo(t *testing.T) {
	n := healSetup(t, nil, none, none, true)
	if healModelsDir() || *n != 0 {
		t.Fatalf("restarts: %d", *n)
	}
}

func TestHealDoesNotLoopWhenARestartDoesNotHelp(t *testing.T) {
	n := healSetup(t, []string{mA}, none, none, true)
	healModelsDir()
	healModelsDir()
	healModelsDir()
	if *n != 1 {
		t.Fatalf("expected a single restart for the same missing model, got %d", *n)
	}
}

func TestHealRepairsAgainWhenOllamaGoesWrongASecondTime(t *testing.T) {
	n := healSetup(t, []string{mA}, none, tagsA, true)
	if !healModelsDir() || *n != 1 {
		t.Fatalf("first repair: %d", *n)
	}
	*n = 0
	if !healModelsDir() || *n != 1 {
		t.Fatalf("second repair, right after the first: %d", *n)
	}
}

func TestHealNotDuringAReply(t *testing.T) {
	n := healSetup(t, []string{mA}, none, none, true)
	j := &chatJob{}
	jobsMu.Lock()
	jobs["heal-test-job"] = j
	jobsMu.Unlock()
	defer func() { jobsMu.Lock(); delete(jobs, "heal-test-job"); jobsMu.Unlock() }()
	if healModelsDir() || *n != 0 {
		t.Fatalf("restarted during a reply")
	}
}
