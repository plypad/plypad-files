// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Replaced in tests.
var (
	servedModelsDir = currentModelsDir
	restartOllama   = func() { stopOllama(); ensureOllama() }
)

var (
	healRun   sync.Mutex
	healMu    sync.Mutex
	healTried string
)

// manifestNames lists the models in a models folder by their Ollama names.
func manifestNames(dir string) []string {
	root := filepath.Join(dir, "manifests")
	var out []string
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) != 4 {
			return nil
		}
		host, ns, name, tag := parts[0], parts[1], parts[2], parts[3]
		switch {
		case host == "registry.ollama.ai" && ns == "library":
			out = append(out, name+":"+tag)
		case host == "registry.ollama.ai":
			out = append(out, ns+"/"+name+":"+tag)
		default:
			out = append(out, host+"/"+ns+"/"+name+":"+tag)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func servedModelNames() (map[string]bool, bool) {
	resp, err := (&http.Client{Timeout: 8 * time.Second}).Get(ollamaBase + "/api/tags")
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	var tags struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&tags) != nil {
		return nil, false
	}
	have := map[string]bool{}
	for _, m := range tags.Models {
		have[strings.ToLower(m.Name)] = true
	}
	return have, true
}

// healModelsDir restarts Ollama when it serves a folder other than the chosen one; reports whether it did.
func healModelsDir() bool {
	healRun.Lock()
	defer healRun.Unlock()
	if _, err := os.Stat(modelsDirFlag()); err != nil {
		return false
	}
	want := manifestNames(servedModelsDir())
	if len(want) == 0 {
		return false
	}
	have, ok := servedModelNames()
	if !ok {
		return false
	}
	var missing []string
	for _, n := range want {
		if !have[strings.ToLower(n)] {
			missing = append(missing, n)
		}
	}
	if len(missing) == 0 {
		healMu.Lock()
		healTried = ""
		healMu.Unlock()
		return false
	}
	if activePulls() > 0 || chatJobsRunning() > 0 {
		return false
	}
	sig := strings.Join(missing, "|")
	healMu.Lock()
	tried := sig == healTried
	healMu.Unlock()
	if tried {
		return false
	}

	restartOllama()

	if after, ok := servedModelNames(); ok {
		for _, n := range missing {
			if !after[strings.ToLower(n)] {
				healMu.Lock()
				healTried = sig
				healMu.Unlock()
				break
			}
		}
	}
	return true
}
