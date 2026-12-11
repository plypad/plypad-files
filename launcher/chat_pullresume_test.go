// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"os"
	"testing"
)

func TestRememberedDownloads(t *testing.T) {
	old := configDir
	configDir = t.TempDir()
	t.Cleanup(func() { configDir = old })

	if got := savedPulls(); len(got) != 0 {
		t.Fatalf("empty at first: %v", got)
	}
	rememberPull("qwen3:4b", true)
	rememberPull("hf.co/author/model-gguf:q4_k_m", true)
	rememberPull("qwen3:4b", true)
	if got := savedPulls(); len(got) != 2 || got[0] != "hf.co/author/model-gguf:q4_k_m" || got[1] != "qwen3:4b" {
		t.Fatalf("after starting two: %v", got)
	}
	rememberPull("qwen3:4b", false)
	if got := savedPulls(); len(got) != 1 || got[0] != "hf.co/author/model-gguf:q4_k_m" {
		t.Fatalf("after one finished: %v", got)
	}
	(&pullJob{name: "hf.co/author/model-gguf:q4_k_m"}).finish("cancelled")
	if _, err := os.Stat(pullsFile()); !os.IsNotExist(err) {
		t.Fatalf("nothing left to continue: the file must be gone (%v)", err)
	}
	os.WriteFile(pullsFile(), []byte("{not json"), 0o600)
	if got := savedPulls(); len(got) != 0 {
		t.Fatalf("damaged file: %v", got)
	}
}
