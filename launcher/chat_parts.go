// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Large chat request bodies from a remote browser arrive as parts first, then the request names them with ?parts=<id>.
const (
	chatPartMax   = 256 << 10
	chatPartsMax  = 4096
	chatPartsKeep = 10 * time.Minute
	chatPartsHeld = 2 * chatMaxBody
)

const partsIncomplete = "The message did not arrive completely. Send it again."

type chatPartSet struct {
	parts   [][]byte
	have    []bool
	got     int
	size    int
	created time.Time
}

var (
	partsMu   sync.Mutex
	partSets  = map[string]*chatPartSet{}
	partsHeld int
)

// validPartsID accepts the ids the page generates: 16 to 64 hex digits.
func validPartsID(id string) bool {
	if len(id) < 16 || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// dropPartsLocked forgets one set; partsMu must be held.
func dropPartsLocked(id string) {
	if s := partSets[id]; s != nil {
		partsHeld -= s.size
		delete(partSets, id)
	}
}

// sweepPartsLocked forgets sets that were never used; partsMu must be held.
func sweepPartsLocked() {
	for id, s := range partSets {
		if time.Since(s.created) > chatPartsKeep {
			dropPartsLocked(id)
		}
	}
}

// POST /api/chat/part?id=&i=&n=: stores part i of n of a request body.
func handleChatPart(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	q := r.URL.Query()
	id := q.Get("id")
	i, err1 := strconv.Atoi(q.Get("i"))
	n, err2 := strconv.Atoi(q.Get("n"))
	if !validPartsID(id) || err1 != nil || err2 != nil || n < 1 || n > chatPartsMax || i < 0 || i >= n {
		writeJSON(w, 400, map[string]any{"error": "bad request"})
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, chatPartMax))
	if err != nil {
		writeJSON(w, 413, map[string]any{"error": "too large"})
		return
	}
	partsMu.Lock()
	defer partsMu.Unlock()
	sweepPartsLocked()
	s := partSets[id]
	if s == nil {
		s = &chatPartSet{parts: make([][]byte, n), have: make([]bool, n), created: time.Now()}
		partSets[id] = s
	}
	if len(s.parts) != n {
		writeJSON(w, 400, map[string]any{"error": "bad request"})
		return
	}
	old := len(s.parts[i])
	if s.size-old+len(b) > chatMaxBody || partsHeld-old+len(b) > chatPartsHeld {
		dropPartsLocked(id)
		writeJSON(w, 413, map[string]any{"error": "This message is too large to send."})
		return
	}
	if !s.have[i] {
		s.have[i] = true
		s.got++
	}
	s.parts[i] = b
	s.size += len(b) - old
	partsHeld += len(b) - old
	writeJSON(w, 200, map[string]any{"ok": true})
}

// takeParts removes a complete set and returns its bytes joined in order.
func takeParts(id string) ([]byte, bool) {
	partsMu.Lock()
	defer partsMu.Unlock()
	s := partSets[id]
	if s == nil {
		return nil, false
	}
	dropPartsLocked(id)
	if s.got != len(s.parts) {
		return nil, false
	}
	return bytes.Join(s.parts, nil), true
}

// withParts serves h with the stored parts as the request body when the URL names them.
func withParts(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("parts")
		if id == "" {
			h(w, r)
			return
		}
		b, ok := takeParts(id)
		if !ok {
			writeJSON(w, 400, map[string]any{"error": partsIncomplete})
			return
		}
		r2 := r.Clone(r.Context())
		r2.Body = io.NopCloser(bytes.NewReader(b))
		r2.ContentLength = int64(len(b))
		h(w, r2)
	}
}
