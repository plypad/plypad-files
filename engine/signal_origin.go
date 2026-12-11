// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

func signalOriginOn() bool {
	return strings.ToLower(strings.TrimSpace(os.Getenv("PLYPOD_SIGNAL_ORIGIN"))) != "off"
}

// senderKeyAlias returns a non-canonical sender key found in the payload, or "".
func senderKeyAlias(payload json.RawMessage) string {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(payload, &m); err != nil {
		return ""
	}
	for k := range m {
		if k != "sender" && strings.EqualFold(k, "sender") {
			return k
		}
	}
	return ""
}

// forgedSignal returns the reason a signal is rejected, or "".
func forgedSignal(msg SignalMessage) string {
	if !signalOriginOn() {
		return ""
	}
	if k := senderKeyAlias(msg.Payload); k != "" {
		return fmt.Sprintf("payload has a second sender key %q", k)
	}
	return ""
}
