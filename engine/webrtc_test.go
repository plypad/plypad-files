// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"net/http"
	"time"

	"fmt"
	"testing"
)

func TestSessionKey(t *testing.T) {
	tests := []struct {
		reqID, email, want string
	}{
		{"req-123", "user@example.com", "req-123"},
		{"", "user@example.com", "user@example.com"},
		{"", "", "default"},
		{"req-456", "", "req-456"},
	}
	for _, tt := range tests {
		got := sessionKey(tt.reqID, tt.email)
		if got != tt.want {
			t.Errorf("sessionKey(%q, %q) = %q, want %q", tt.reqID, tt.email, got, tt.want)
		}
	}
}

func TestMaxSessionsConst(t *testing.T) {
	if maxSessions != 5 {
		t.Errorf("maxSessions = %d, want 5", maxSessions)
	}
}

func TestListSessionsEmpty(t *testing.T) {
	cfg := Config{LocalURL: "http://127.0.0.1:5000", DeviceID: "test-device"}
	a := &Agent{cfg: cfg}
	h := NewWebRTCHandler(cfg, a)

	sessions := h.ListSessions()
	if len(sessions) != 0 {
		t.Errorf("ListSessions() returned %d sessions, want 0", len(sessions))
	}
}

func TestCloseSessionNotFound(t *testing.T) {
	cfg := Config{LocalURL: "http://127.0.0.1:5000", DeviceID: "test-device"}
	a := &Agent{cfg: cfg}
	h := NewWebRTCHandler(cfg, a)

	ok := h.CloseSession("nonexistent")
	if ok {
		t.Error("CloseSession(nonexistent) = true, want false")
	}
}

// TestCloseSessionNilPC checks closing a session whose peer connection is not created yet.
func TestCloseSessionNilPC(t *testing.T) {
	cfg := Config{LocalURL: "http://127.0.0.1:5000", DeviceID: "test-device"}
	a := &Agent{cfg: cfg}
	h := NewWebRTCHandler(cfg, a)

	h.sessions["half-open"] = &Session{id: "half-open"} // pc and proxy are still nil

	ok := h.CloseSession("half-open")
	if !ok {
		t.Error("CloseSession(half-open) = false, want true")
	}
	if _, still := h.sessions["half-open"]; still {
		t.Error("session still in the map after close")
	}
}

// TestHandleOfferBusyReleasesLock checks that HandleOffer at full capacity returns early and releases h.mu.
func TestHandleOfferBusyReleasesLock(t *testing.T) {
	cfg := Config{LocalURL: "http://127.0.0.1:5000", DeviceID: "test-device"}
	a := &Agent{cfg: cfg, client: &http.Client{Timeout: 2 * time.Second}}
	h := NewWebRTCHandler(cfg, a)

	for i := 0; i < maxSessions; i++ {
		id := fmt.Sprintf("occupied-%d", i)
		h.sessions[id] = &Session{id: id, createdAt: time.Now()}
	}
	t.Cleanup(func() { // remove placeholder sessions before the cleanup loop sees them
		h.mu.Lock()
		for i := 0; i < maxSessions; i++ {
			delete(h.sessions, fmt.Sprintf("occupied-%d", i))
		}
		h.mu.Unlock()
	})

	done := make(chan struct{})
	go func() {
		h.HandleOffer("v=0\r\n", "new-req", "answer", "someone@example.com", "Someone")
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("HandleOffer did not return within 10s, likely hung")
	}

	if !h.mu.TryLock() {
		t.Fatal("lock not released after rejecting the offer")
	}
	h.mu.Unlock()

	if len(h.sessions) != maxSessions {
		t.Errorf("sessions = %d, want %d: a rejected offer must not evict anyone",
			len(h.sessions), maxSessions)
	}
	if _, created := h.sessions["new-req"]; created {
		t.Error("a rejected offer must not create a session")
	}
}

func TestTruncate(t *testing.T) {
	tests := []struct {
		input string
		n     int
		want  string
	}{
		{"hello", 10, "hello"},
		{"hello world", 5, "hello…"},
		{"", 5, ""},
		{"abc", 3, "abc"},
	}
	for _, tt := range tests {
		got := truncate(tt.input, tt.n)
		if got != tt.want {
			t.Errorf("truncate(%q, %d) = %q, want %q", tt.input, tt.n, got, tt.want)
		}
	}
}

// TestIdleSessionTimeout checks the idle timeout value and that it exceeds the Disconnected grace period.
func TestIdleSessionTimeout(t *testing.T) {
	if idleSessionTimeout != 5*time.Minute {
		t.Fatalf("idleSessionTimeout = %v, want 5m", idleSessionTimeout)
	}
	const disconnectedGrace = 30 * time.Second
	if idleSessionTimeout <= disconnectedGrace {
		t.Fatalf("idle timeout %v is not greater than Disconnected grace %v",
			idleSessionTimeout, disconnectedGrace)
	}
}
