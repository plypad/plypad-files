// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

// Tests for the signal origin check.

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
)

var memberSender = map[string]string{"id": "3", "email": "viewer@example.com", "name": "Viewer"}

type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// Checks that regular signal types are not refused by the origin check.
func TestForgedSignalRegularTypes(t *testing.T) {
	for _, typ := range []string{"webrtc_offer", "offer", "session_disconnect", "webrtc_offer2", "webrtc_offer_up", "candidate"} {
		b, _ := json.Marshal(map[string]interface{}{"sdp": "v=0", "sender": memberSender})
		if why := forgedSignal(SignalMessage{Type: typ, Payload: b}); why != "" {
			t.Errorf("%s with sender refused: %s", typ, why)
		}
	}
	if why := forgedSignal(SignalMessage{Type: "webrtc_offer", Payload: json.RawMessage(`"str"`)}); why != "" {
		t.Errorf("non-object payload of a regular type refused: %s", why)
	}
}
