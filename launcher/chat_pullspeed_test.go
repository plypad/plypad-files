// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"testing"
	"time"
)

func TestPullSpeed(t *testing.T) {
	p := &pullJob{}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if s := p.pullSpeed(1000, t0); s != -1 {
		t.Fatalf("first look: %v", s)
	}
	if s := p.pullSpeed(3000, t0.Add(2*time.Second)); s != -1 {
		t.Fatalf("too soon to tell: %v", s)
	}
	if s := p.pullSpeed(11000, t0.Add(10*time.Second)); s != 1000 {
		t.Fatalf("10 000 bytes in 10 s: %v", s)
	}
	if s := p.pullSpeed(11500, t0.Add(12*time.Second)); s != 1000 {
		t.Fatalf("between two measurements the last one stands: %v", s)
	}
	if s := p.pullSpeed(11000, t0.Add(20*time.Second)); s != 0 {
		t.Fatalf("nothing arrived: %v", s)
	}
	if s := p.pullSpeed(500, t0.Add(30*time.Second)); s != -1 {
		t.Fatalf("the count went back (a new layer set): start over, got %v", s)
	}
}
