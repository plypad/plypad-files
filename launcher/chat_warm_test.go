// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// warmFake starts a stand-in Ollama that records warm-up requests.
func warmFake(t *testing.T, loaded string) (calls func() []string) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/version":
			w.Write([]byte(`{"version":"0"}`))
		case "/api/ps":
			if loaded != "" {
				w.Write([]byte(`{"models":[{"name":"` + loaded + `","size":100,"size_vram":100}]}`))
			} else {
				w.Write([]byte(`{"models":[]}`))
			}
		case "/api/generate":
			b := make([]byte, 4096)
			n, _ := r.Body.Read(b)
			mu.Lock()
			got = append(got, string(b[:n]))
			mu.Unlock()
			w.Write([]byte(`{"done":true}`))
		}
	}))
	old := ollamaBase
	ollamaBase = srv.URL
	t.Cleanup(func() { ollamaBase = old; srv.Close() })
	return func() []string { mu.Lock(); defer mu.Unlock(); return append([]string{}, got...) }
}

func warmPost(body string) string {
	rec := httptest.NewRecorder()
	handleChatWarm(rec, httptest.NewRequest("POST", "/api/chat/warm", strings.NewReader(body)))
	return strings.TrimSpace(rec.Body.String())
}

func waitCalls(calls func() []string, n int) []string {
	for i := 0; i < 100 && len(calls()) < n; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(60 * time.Millisecond)
	return calls()
}

func TestWarmLoadsAModelThatIsNotInMemory(t *testing.T) {
	calls := warmFake(t, "")
	out := warmPost(`{"model":"warm-a:1b"}`)
	if !strings.Contains(out, `"loading":true`) {
		t.Fatalf("answer: %s", out)
	}
	got := waitCalls(calls, 1)
	if len(got) != 1 || !strings.Contains(got[0], `"model":"warm-a:1b"`) || !strings.Contains(got[0], `"num_ctx"`) || strings.Contains(got[0], "prompt") {
		t.Fatalf("Ollama was asked: %v", got)
	}
}

func TestWarmProcessorOnlyAsksForNoGraphicsLayers(t *testing.T) {
	calls := warmFake(t, "")
	warmPost(`{"model":"warm-b:1b","cpu_only":true}`)
	got := waitCalls(calls, 1)
	if len(got) != 1 || !strings.Contains(got[0], `"num_gpu":0`) {
		t.Fatalf("Ollama was asked: %v", got)
	}
}

func TestWarmLeavesALoadedModelAlone(t *testing.T) {
	calls := warmFake(t, "warm-c:1b")
	out := warmPost(`{"model":"warm-c:1b"}`)
	if !strings.Contains(out, `"loaded":true`) || len(waitCalls(calls, 1)) != 0 {
		t.Fatalf("answer %s, calls %v", out, calls())
	}
}

func TestWarmDoesNothingForCloudModelsOrDuringAReply(t *testing.T) {
	calls := warmFake(t, "")
	if out := warmPost(`{"model":"cloud:abc"}`); !strings.Contains(out, `"loading":false`) {
		t.Fatalf("cloud: %s", out)
	}
	j := &chatJob{}
	jobsMu.Lock()
	jobs["warm-test-job"] = j
	jobsMu.Unlock()
	defer func() { jobsMu.Lock(); delete(jobs, "warm-test-job"); jobsMu.Unlock() }()
	if out := warmPost(`{"model":"warm-d:1b"}`); !strings.Contains(out, `"loading":false`) {
		t.Fatalf("during a reply: %s", out)
	}
	if got := waitCalls(calls, 1); len(got) != 0 {
		t.Fatalf("Ollama was asked: %v", got)
	}
}

func TestWarmRejectsNonsense(t *testing.T) {
	rec := httptest.NewRecorder()
	handleChatWarm(rec, httptest.NewRequest("POST", "/api/chat/warm", strings.NewReader(`{}`)))
	if rec.Code != 400 {
		t.Fatalf("empty model: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	handleChatWarm(rec, httptest.NewRequest("GET", "/api/chat/warm", nil))
	if rec.Code != 405 {
		t.Fatalf("GET: %d", rec.Code)
	}
}
