// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func offerMsg(typ, reqID, sdp string) SignalMessage {
	p, _ := json.Marshal(map[string]interface{}{
		"type":   "offer",
		"sdp":    sdp,
		"sender": map[string]string{"email": "a@example.com", "name": "A"},
	})
	return SignalMessage{Type: typ, Payload: p, ReqID: reqID}
}

func rawMsg(typ, reqID, payload string) SignalMessage {
	return SignalMessage{Type: typ, Payload: json.RawMessage(payload), ReqID: reqID}
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func newTestStore(t *testing.T, on bool) (*signalSeenStore, string, *fakeClock) {
	t.Helper()
	path := filepath.Join(t.TempDir(), signalSeenFile)
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	return openSignalSeen(path, on, clk.now), path, clk
}

func TestSignalRepeatOffer(t *testing.T) {
	s, _, _ := newTestStore(t, true)
	first := offerMsg("offer", "req-1", "v=0\r\no=- 1 2 IN IP4 127.0.0.1\r\n")
	if s.repeat(first) {
		t.Fatal("first offer treated as a repeat")
	}
	if !s.repeat(first) {
		t.Fatal("same offer sent twice not detected as a repeat")
	}
	rebuild := offerMsg("offer", "req-1", "v=0\r\no=- 9 2 IN IP4 127.0.0.1\r\n")
	if s.repeat(rebuild) {
		t.Fatal("tab rebuild (same req_id, new SDP) blocked")
	}
	if !s.repeat(rebuild) {
		t.Fatal("repeated rebuild not detected")
	}
	other := offerMsg("offer", "req-2", "v=0\r\no=- 1 2 IN IP4 127.0.0.1\r\n")
	if s.repeat(other) {
		t.Fatal("another tab (different req_id) blocked")
	}
}

func TestSignalRepeatAllOfferTypes(t *testing.T) {
	s, _, _ := newTestStore(t, true)
	for i, typ := range []string{"webrtc_offer", "offer", "webrtc_offer2", "webrtc_offer3", "webrtc_offer4", "webrtc_offer_up"} {
		m := offerMsg(typ, fmt.Sprintf("r%d", i), fmt.Sprintf("v=0\r\nsdp-%d\r\n", i))
		if s.repeat(m) {
			t.Fatalf("%s: first treated as a repeat", typ)
		}
		if !s.repeat(m) {
			t.Fatalf("%s: repeat not detected", typ)
		}
	}
}

// The same payload may arrive with different key order and escaping.
func TestSignalRepeatJSONForms(t *testing.T) {
	s, _, _ := newTestStore(t, true)
	a := rawMsg("offer", "r", `{"type":"offer","sdp":"v=0\r\na=x:<1>&\r\n","sender":{"email":"a@b","name":"N"}}`)
	b := rawMsg("offer", "r", `{"sender": {"name": "N", "email": "a@b"}, "sdp": "v=0\r\na=x:\u003c1\u003e\u0026\r\n", "type": "offer"}`)
	if s.repeat(a) {
		t.Fatal("first treated as a repeat")
	}
	if !s.repeat(b) {
		t.Fatal("same SDP in a different JSON form not detected as a repeat")
	}
}

func TestSignalRepeatPassThrough(t *testing.T) {
	s, _, _ := newTestStore(t, true)
	msgs := []SignalMessage{
		rawMsg("candidate", "r", `{"candidate":"candidate:1 1 udp 1 192.0.2.4 5 typ host","sdpMid":"0","sdpMLineIndex":0}`),
		rawMsg("webrtc_candidate", "r", `{"candidate":"c"}`),
		rawMsg("webrtc_candidate2", "r::d2", `{"candidate":"c"}`),
		rawMsg("webrtc_candidate_up", "r::up", `{"candidate":"c"}`),
		rawMsg("session_disconnect", "", `{"id":"r","sender":{"email":"a@b"}}`),
		rawMsg("something_new", "", `{"sdp":"v=0"}`),
		offerMsg("offer", "r", ""),
		rawMsg("offer", "r", `not json`),
	}
	for _, m := range msgs {
		for i := 0; i < 3; i++ {
			if s.repeat(m) {
				t.Fatalf("%s (attempt %d) must not be blocked", m.Type, i+1)
			}
		}
	}
	if len(s.seen) != 0 {
		t.Fatalf("untracked types stored in memory: %v", s.seen)
	}
}

func TestSignalRepeatTTL(t *testing.T) {
	s, _, clk := newTestStore(t, true)
	m := offerMsg("offer", "r", "v=0\r\nttl\r\n")
	s.repeat(m)
	clk.t = clk.t.Add(signalSeenTTL - time.Second)
	if !s.repeat(m) {
		t.Fatal("repeat within TTL not detected")
	}
	clk.t = clk.t.Add(2 * time.Second)
	if s.repeat(m) {
		t.Fatal("offer should run again after TTL")
	}
}

func TestSignalRepeatOff(t *testing.T) {
	s, path, _ := newTestStore(t, false)
	m := offerMsg("offer", "r", "v=0\r\noff\r\n")
	for i := 0; i < 3; i++ {
		if s.repeat(m) {
			t.Fatal("off: repeat must not be blocked")
		}
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("off: memory file must not be created")
	}
}

func TestSignalSeenPersist(t *testing.T) {
	s, path, clk := newTestStore(t, true)
	m1 := offerMsg("offer", "r1", "v=0\r\np1\r\n")
	m2 := offerMsg("offer", "r2", "v=0\r\np2\r\n")
	s.repeat(m1)
	s.repeat(m2)
	s.save()

	s2 := openSignalSeen(path, true, clk.now)
	if !s2.repeat(m1) || !s2.repeat(m2) {
		t.Fatal("memory not restored after restart")
	}

	clk.t = clk.t.Add(signalSeenTTL + time.Minute)
	s3 := openSignalSeen(path, true, clk.now)
	if len(s3.seen) != 0 {
		t.Fatalf("expired entries loaded: %v", s3.seen)
	}
}

func TestSignalSeenCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), signalSeenFile)
	if err := os.WriteFile(path, []byte("{oops"), 0600); err != nil {
		t.Fatal(err)
	}
	s := openSignalSeen(path, true, time.Now)
	m := offerMsg("offer", "r", "v=0\r\ncorrupt\r\n")
	if s.repeat(m) || !s.repeat(m) {
		t.Fatal("with a corrupt file, dedup must work in memory")
	}
	s.save()
	data, _ := os.ReadFile(path)
	var back map[string]int64
	if json.Unmarshal(data, &back) != nil || len(back) != 1 {
		t.Fatalf("corrupt file not rewritten with valid data: %q", data)
	}
}

func TestSignalSeenUnwritable(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	s := openSignalSeen(filepath.Join(blocker, signalSeenFile), true, time.Now)
	m := offerMsg("offer", "r", "v=0\r\nro\r\n")
	if s.repeat(m) || !s.repeat(m) {
		t.Fatal("without disk writes, dedup must work in memory")
	}
	s.save()
	if !s.warn {
		t.Fatal("write failure not flagged")
	}
}

func TestSignalSeenCap(t *testing.T) {
	s, _, clk := newTestStore(t, true)
	var last SignalMessage
	for i := 0; i < signalSeenMax+50; i++ {
		clk.t = clk.t.Add(time.Millisecond * 1500)
		last = offerMsg("offer", fmt.Sprintf("r%d", i), fmt.Sprintf("v=0\r\ncap-%d\r\n", i))
		s.repeat(last)
	}
	if len(s.seen) > signalSeenMax {
		t.Fatalf("memory grew to %d (> %d)", len(s.seen), signalSeenMax)
	}
	if !s.repeat(last) {
		t.Fatal("newest entry evicted")
	}
}

func TestSignalSeenConcurrent(t *testing.T) {
	s, _, _ := newTestStore(t, true)
	var executed int64
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				m := offerMsg("offer", fmt.Sprintf("r%d", i), fmt.Sprintf("v=0\r\nc-%d\r\n", i))
				if !s.repeat(m) {
					atomic.AddInt64(&executed, 1)
				}
			}
		}()
	}
	wg.Wait()
	if executed != 50 {
		t.Fatalf("executed %d times, want exactly 50 (one per offer)", executed)
	}
}

// Checks that handleMessage skips repeated offers; with no free slots each executed offer
// produces exactly one busy answer on /api/signal/send.
func TestHandleMessageSkipsRepeatedOffer(t *testing.T) {
	var answers int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/signal/send" {
			atomic.AddInt64(&answers, 1)
		}
		w.WriteHeader(201)
	}))
	defer srv.Close()

	signalSeenOnce.Do(func() {})
	prev := signalSeen
	signalSeen = openSignalSeen(filepath.Join(t.TempDir(), signalSeenFile), true, time.Now)
	defer func() { signalSeen = prev }()

	cfg := Config{LocalURL: "http://127.0.0.1:5000", DeviceID: "test-device", VPSURL: srv.URL}
	a := &Agent{cfg: cfg, client: &http.Client{Timeout: 2 * time.Second}}
	a.handler = NewWebRTCHandler(cfg, a)
	for i := 0; i < maxSessions; i++ {
		id := fmt.Sprintf("occupied-%d", i)
		a.handler.sessions[id] = &Session{id: id, createdAt: time.Now()}
	}
	t.Cleanup(func() { // remove stub sessions before the cleanup loop sees them
		a.handler.mu.Lock()
		for i := 0; i < maxSessions; i++ {
			delete(a.handler.sessions, fmt.Sprintf("occupied-%d", i))
		}
		a.handler.mu.Unlock()
	})

	waitAnswers := func(want int64) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if atomic.LoadInt64(&answers) >= want {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
		if got := atomic.LoadInt64(&answers); got != want {
			t.Fatalf("got %d answers, want %d", got, want)
		}
	}

	m := offerMsg("offer", "tab-1", "v=0\r\nhm-1\r\n")
	a.handleMessage(m)
	waitAnswers(1)
	a.handleMessage(m)
	waitAnswers(1)
	a.handleMessage(offerMsg("offer", "tab-1", "v=0\r\nhm-2\r\n"))
	waitAnswers(2)
}

// Checks that the background saver writes the memory to disk, batching updates.
func TestSignalSeenSaverWrites(t *testing.T) {
	dir, err := os.MkdirTemp("", "seen-saver-")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, signalSeenFile)
	s := newSignalSeenStore(path, true, time.Now)
	for i := 0; i < 5; i++ {
		s.repeat(offerMsg("offer", fmt.Sprintf("r%d", i), fmt.Sprintf("v=0\r\nsaver-%d\r\n", i)))
	}
	var back map[string]int64
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && json.Unmarshal(data, &back) == nil && len(back) == 5 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(back) != 5 {
		t.Fatalf("file has %d entries, want 5", len(back))
	}
	if _, err := os.Stat(path + ".tmp"); err == nil {
		t.Fatal("temporary file not removed")
	}
	time.Sleep(1200 * time.Millisecond) // saver sleeps after a write
	os.RemoveAll(dir)
}
