// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"fmt"
	"strings"
)

// startFailure reports whether an Ollama error means the model failed to start.
func startFailure(raw string) bool {
	low := strings.ToLower(raw)
	for _, sign := range []string{
		"process has terminated", "process no longer running", "cuda error", "out of memory", "requires more system memory",
		"unable to allocate", "failed to load model", "error loading model", "insufficient memory",
	} {
		if strings.Contains(low, sign) {
			return true
		}
	}
	return false
}

// runErrorWords explains a failed start. sizeGB is the model's size on disk (0 = unknown).
func runErrorWords(raw string, sizeGB, ramGB, vramGB float64) string {
	if !startFailure(raw) {
		return raw
	}
	detail := strings.Join(strings.Fields(raw), " ")
	if len(detail) > 70 {
		detail = detail[:70] + "…"
	}
	var msg string
	if sizeGB > 0 && ramGB > 0 && fitFor(sizeGB, ramGB, vramGB) == "no" {
		const gib = 1e9 / (1 << 30)
		mem := fmt.Sprintf("%.0f GB of memory", ramGB*gib)
		if vramGB > 0 {
			mem += fmt.Sprintf(" and %.0f GB of graphics memory", vramGB*gib)
		}
		msg = fmt.Sprintf("This model is too large for this PC: it takes %.1f GB, and the PC has %s. Install a smaller model, or a smaller variant of this one.", sizeGB, mem)
	} else {
		msg = "The model could not be started. Either there is not enough free memory for it right now (close programs that use the graphics card or a lot of memory and try again), or what was installed is not a complete chat model - then delete it and install another one."
	}
	return msg + " (Ollama: " + detail + ")"
}

func runErrorText(model, raw string) string {
	if !startFailure(raw) {
		return raw
	}
	var size int64
	for _, m := range listInstalled() {
		if m.Name == model {
			size = m.Size
		}
	}
	return runErrorWords(raw, float64(size)/1e9, float64(sysRAM())/1e9, float64(sysVRAM())/1e9)
}

// tooLargeWords explains why a model must not be started here, or returns "".
func tooLargeWords(sizeGB, ramGB, vramGB float64) string {
	if sizeGB <= 0 || ramGB <= 0 || fitFor(sizeGB, ramGB, vramGB) != "no" {
		return ""
	}
	const gib = 1e9 / (1 << 30)
	mem := fmt.Sprintf("%.0f GB of memory", ramGB*gib)
	if vramGB > 0 {
		mem += fmt.Sprintf(" and %.0f GB of graphics memory", vramGB*gib)
	}
	return fmt.Sprintf("This model is too large for this PC: it takes %.1f GB, and the PC has %s. Starting it would make the whole PC stop responding, so it is not started. Install a smaller model, or a smaller variant of this one.", sizeGB, mem)
}

func tooLargeMsg(model string) string {
	for _, m := range listInstalled() {
		if m.Name == model {
			return tooLargeWords(float64(m.Size)/1e9, float64(sysRAM())/1e9, float64(sysVRAM())/1e9)
		}
	}
	return ""
}
