// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func postPart(t *testing.T, id string, i, n int, b []byte) int {
	t.Helper()
	r := httptest.NewRequest("POST", "/api/chat/part?id="+id+"&i="+strconv.Itoa(i)+"&n="+strconv.Itoa(n), bytes.NewReader(b))
	w := httptest.NewRecorder()
	handleChatPart(w, r)
	return w.Code
}

func echoBody(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	w.Header().Set("X-Len", strconv.Itoa(int(r.ContentLength)))
	w.Write(b)
}

func resetParts() {
	partsMu.Lock()
	partSets = map[string]*chatPartSet{}
	partsHeld = 0
	partsMu.Unlock()
}

func TestPartsJoinInOrder(t *testing.T) {
	resetParts()
	id := "0123456789abcdef"
	want := bytes.Repeat([]byte("abcdefghij"), 20000)
	const size = 48 * 1024
	n := (len(want) + size - 1) / size
	for i := n - 1; i >= 0; i-- {
		end := (i + 1) * size
		if end > len(want) {
			end = len(want)
		}
		if c := postPart(t, id, i, n, want[i*size:end]); c != 200 {
			t.Fatalf("part %d: %d", i, c)
		}
	}
	w := httptest.NewRecorder()
	withParts(echoBody)(w, httptest.NewRequest("POST", "/api/chat/save?parts="+id, nil))
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), want) {
		t.Fatalf("code %d, got %d bytes, want %d", w.Code, w.Body.Len(), len(want))
	}
	if w.Header().Get("X-Len") != strconv.Itoa(len(want)) {
		t.Fatalf("content length %s", w.Header().Get("X-Len"))
	}
	if partsHeld != 0 || len(partSets) != 0 {
		t.Fatalf("parts left: %d bytes, %d sets", partsHeld, len(partSets))
	}
	w = httptest.NewRecorder()
	withParts(echoBody)(w, httptest.NewRequest("POST", "/api/chat/save?parts="+id, nil))
	if w.Code != 400 {
		t.Fatalf("second use: %d", w.Code)
	}
}

func TestPartsMissingOne(t *testing.T) {
	resetParts()
	id := "fedcba9876543210"
	postPart(t, id, 0, 3, []byte("a"))
	postPart(t, id, 2, 3, []byte("c"))
	w := httptest.NewRecorder()
	withParts(echoBody)(w, httptest.NewRequest("POST", "/api/chat/generate?parts="+id, nil))
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 400 || out["error"] != partsIncomplete {
		t.Fatalf("code %d, body %s", w.Code, w.Body.String())
	}
	if len(partSets) != 0 || partsHeld != 0 {
		t.Fatal("incomplete set was kept")
	}
}

func TestPartsResentPartCountsOnce(t *testing.T) {
	resetParts()
	id := "00112233445566778899aabbccddeeff"
	postPart(t, id, 0, 2, []byte("xx"))
	postPart(t, id, 0, 2, []byte("abc"))
	postPart(t, id, 1, 2, []byte("de"))
	w := httptest.NewRecorder()
	withParts(echoBody)(w, httptest.NewRequest("POST", "/api/chat/save?parts="+id, nil))
	if w.Code != 200 || w.Body.String() != "abcde" {
		t.Fatalf("code %d, body %q", w.Code, w.Body.String())
	}
	if partsHeld != 0 {
		t.Fatalf("held %d", partsHeld)
	}
}

func TestPartsBadRequests(t *testing.T) {
	resetParts()
	for _, q := range []string{
		"id=short&i=0&n=1",
		"id=0123456789ABCDEF&i=0&n=1",
		"id=0123456789abcdeg&i=0&n=1",
		"id=0123456789abcdef&i=1&n=1",
		"id=0123456789abcdef&i=-1&n=1",
		"id=0123456789abcdef&i=0&n=0",
		"id=0123456789abcdef&i=0&n=5000",
		"id=0123456789abcdef&i=x&n=1",
	} {
		w := httptest.NewRecorder()
		handleChatPart(w, httptest.NewRequest("POST", "/api/chat/part?"+q, strings.NewReader("a")))
		if w.Code != 400 {
			t.Errorf("%s: %d", q, w.Code)
		}
	}
	w := httptest.NewRecorder()
	handleChatPart(w, httptest.NewRequest("GET", "/api/chat/part?id=0123456789abcdef&i=0&n=1", nil))
	if w.Code != 405 {
		t.Errorf("GET: %d", w.Code)
	}
	postPart(t, "0123456789abcdef", 0, 2, []byte("a"))
	if c := postPart(t, "0123456789abcdef", 0, 3, []byte("a")); c != 400 {
		t.Errorf("changed count: %d", c)
	}
}

func TestPartTooLarge(t *testing.T) {
	resetParts()
	if c := postPart(t, "0123456789abcdef", 0, 1, make([]byte, chatPartMax+1)); c != 413 {
		t.Fatalf("got %d", c)
	}
	if len(partSets) != 0 {
		t.Fatal("oversized part was kept")
	}
}

func TestPartsTotalLimit(t *testing.T) {
	resetParts()
	partsMu.Lock()
	partsHeld = chatPartsHeld - 10
	partsMu.Unlock()
	if c := postPart(t, "aaaaaaaaaaaaaaaa", 0, 1, make([]byte, 11)); c != 413 {
		t.Fatalf("got %d", c)
	}
	partsMu.Lock()
	left := partsHeld
	partsMu.Unlock()
	if left != chatPartsHeld-10 {
		t.Fatalf("held %d", left)
	}
	resetParts()
}

func TestPartsOldSetsSwept(t *testing.T) {
	resetParts()
	postPart(t, "bbbbbbbbbbbbbbbb", 0, 2, []byte("abc"))
	partsMu.Lock()
	partSets["bbbbbbbbbbbbbbbb"].created = time.Now().Add(-chatPartsKeep - time.Second)
	partsMu.Unlock()
	postPart(t, "cccccccccccccccc", 0, 2, []byte("d"))
	partsMu.Lock()
	_, old := partSets["bbbbbbbbbbbbbbbb"]
	held := partsHeld
	partsMu.Unlock()
	if old || held != 1 {
		t.Fatalf("old set kept: %v, held %d", old, held)
	}
	resetParts()
}

func TestWithoutPartsPassesThrough(t *testing.T) {
	w := httptest.NewRecorder()
	withParts(echoBody)(w, httptest.NewRequest("POST", "/api/chat/save", strings.NewReader(`{"id":"x"}`)))
	if w.Code != 200 || w.Body.String() != `{"id":"x"}` {
		t.Fatalf("code %d, body %q", w.Code, w.Body.String())
	}
}

func TestPollReportsChecking(t *testing.T) {
	j := &chatJob{gpuPct: -1, checking: true}
	jobsMu.Lock()
	jobs["checkjob"] = j
	jobsMu.Unlock()
	defer func() { jobsMu.Lock(); delete(jobs, "checkjob"); jobsMu.Unlock() }()
	w := httptest.NewRecorder()
	handleChatPoll(w, httptest.NewRequest("GET", "/api/chat/poll?job=checkjob&c=0&t=0", nil))
	var out map[string]any
	if json.Unmarshal(w.Body.Bytes(), &out) != nil || out["checking"] != true {
		t.Fatalf("poll: %s", w.Body.String())
	}
}
