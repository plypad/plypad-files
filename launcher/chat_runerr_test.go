// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"strings"
	"testing"
)

const crashText = "llama-server process has terminated: exit status 0xc0000409: The system detected an overrun of a stack-based buffer in this application. This overrun could potentially allow a malicious user to gain control of this application.: CUDA error\nCUDA error: shared object initialization failed"

func TestRunErrorTooLargeModel(t *testing.T) {
	got := runErrorWords(crashText, 39.5, 17.1, 8.6)
	for _, part := range []string{"too large for this PC", "39.5 GB", "16 GB of memory", "8 GB of graphics memory", "smaller", "(Ollama: llama-server process has terminated"} {
		if !strings.Contains(got, part) {
			t.Errorf("missing %q in: %s", part, got)
		}
	}
	if strings.Contains(got, "malicious user") || strings.Contains(got, "\n") {
		t.Errorf("the frightening tail must be cut off: %s", got)
	}
	if noCard := runErrorWords(crashText, 39.5, 17.1, 0); strings.Contains(noCard, "graphics memory") {
		t.Errorf("no graphics card, none mentioned: %s", noCard)
	}
}

func TestRunErrorModelThatShouldFit(t *testing.T) {
	got := runErrorWords("model requires more system memory (5.1 GiB) than is available (3.2 GiB)", 4.7, 16, 8)
	if !strings.Contains(got, "not a complete chat model") || strings.Contains(got, "too large for this PC") || !strings.Contains(got, "(Ollama: model requires more system memory") {
		t.Errorf("%s", got)
	}
	if got := runErrorWords(crashText, 0, 16, 8); !strings.Contains(got, "could not be started") {
		t.Errorf("unknown size: %s", got)
	}
}

func TestRunErrorOtherErrorsAreLeftAsTheyAre(t *testing.T) {
	for _, raw := range []string{`model "x:1b" not found, try pulling it first`, "invalid character 'a' in request", ""} {
		if got := runErrorWords(raw, 39.5, 16, 8); got != raw {
			t.Errorf("%q became %q", raw, got)
		}
	}
}

func TestTooLargeModelsAreNotStarted(t *testing.T) {
	msg := tooLargeWords(39.5, 17.1, 8.6)
	for _, part := range []string{"too large for this PC", "39.5 GB", "16 GB of memory", "8 GB of graphics memory", "not started", "smaller"} {
		if !strings.Contains(msg, part) {
			t.Errorf("missing %q in: %s", part, msg)
		}
	}
	for _, c := range []struct{ size, ram, vram float64 }{{2.5, 17.1, 8.6}, {9.3, 17.1, 8.6}, {14, 17.1, 8.6}, {4.7, 17.1, 0}, {0, 17.1, 8.6}, {39.5, 0, 0}} {
		if got := tooLargeWords(c.size, c.ram, c.vram); got != "" {
			t.Errorf("%.1f GB on %.0f+%.0f refused: %s", c.size, c.ram, c.vram, got)
		}
	}
	if tooLargeWords(25, 17.1, 8.6) == "" || tooLargeWords(12, 17.1, 0) == "" {
		t.Errorf("a model beyond memory was let through")
	}
}
