// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

// Additional session authorization tests.

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/webrtc/v3"
)

func keyHolder(h *WebRTCHandler, id string) (*Session, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.sessions[id]
	return s, ok
}

// Checks that a peer cannot close another user's session, including under concurrent inserts.
func TestCloseSessionAsNoWindow(t *testing.T) {
	t.Setenv("PLYPOD_SHADOW_USERS", writeShadow(t, shadowJSON))
	setGuard(t, "on")
	h := newTestHandler(t)
	if allowed, closed := h.CloseSessionAs("race-id", tViewer); !allowed || closed {
		t.Fatalf("no session: allowed=%v closed=%v", allowed, closed)
	}
	putSession(t, h, "race-id", tOwner, false)
	if allowed, closed := h.CloseSessionAs("race-id", tViewer); allowed || closed {
		t.Fatalf("viewer closed the owner's session: allowed=%v closed=%v", allowed, closed)
	}
	// Concurrent inserts and close attempts.
	var stop int32
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for atomic.LoadInt32(&stop) == 0 {
			p := NewProxy(h.cfg.LocalURL, h.cfg.DeviceID)
			p.SetSenderEmail(tOwner)
			h.mu.Lock()
			h.sessions["race2"] = &Session{id: "race2", proxy: p, createdAt: time.Now()}
			h.mu.Unlock()
			h.mu.Lock()
			delete(h.sessions, "race2")
			h.mu.Unlock()
		}
	}()
	for i := 0; i < 20000; i++ {
		if _, closed := h.CloseSessionAs("race2", tViewer); closed {
			atomic.StoreInt32(&stop, 1)
			wg.Wait()
			t.Fatalf("iteration %d: viewer closed the inserted owner session", i)
		}
	}
	atomic.StoreInt32(&stop, 1)
	wg.Wait()
	putSession(t, h, "own", tViewer, false)
	if allowed, closed := h.CloseSessionAs("own", tViewer); !allowed || !closed {
		t.Fatal("viewer could not close own session")
	}
	putSession(t, h, "vic", tViewer, false)
	if allowed, closed := h.CloseSessionAs("vic", tAdmin); !allowed || !closed {
		t.Fatal("admin could not close a viewer's session")
	}
	putSession(t, h, "vic-owner", tOwner, false)
	if allowed, closed := h.CloseSessionAs("vic-owner", tAdmin); allowed || closed {
		t.Fatal("admin closed the owner's session")
	}
	if allowed, closed := h.CloseSessionAs("vic-owner", tOwner); !allowed || !closed {
		t.Fatal("owner could not close own session")
	}
	setGuard(t, "dry")
	putSession(t, h, "vic2", tOwner, false)
	if allowed, closed := h.CloseSessionAs("vic2", tViewer); !allowed || !closed {
		t.Fatal("dry: behavior changed")
	}
	// No flag and no roles file.
	setGuard(t, "<unset>")
	t.Setenv("PLYPOD_SHADOW_USERS", filepath.Join(t.TempDir(), "none.json"))
	putSession(t, h, "vic3", tOwner, false)
	if allowed, closed := h.CloseSessionAs("vic3", tViewer); !allowed || !closed {
		t.Fatal("no flag: behavior changed")
	}
}

// Checks that a freed session key is not reused by another sender.
func TestFreedKeyNotTakenByMember(t *testing.T) {
	t.Setenv("PLYPOD_SHADOW_USERS", writeShadow(t, shadowJSON))
	resetSessionKeyOwners()
	t.Cleanup(resetSessionKeyOwners)
	h := newTestHandler(t)
	buf := captureLog(t)
	// Stub SDP: the session is created and then dropped on SDP error.
	h.HandleOffer("v=0\r\n", "OWNER-REQ", "webrtc_answer", tOwner, "Owner")
	h.CloseSession("OWNER-REQ") // in case it is still registered
	if _, ok := keyHolder(h, "OWNER-REQ"); ok {
		t.Fatal("key not released")
	}
	before := buf.String()
	h.HandleOffer("v=0\r\n", "OWNER-REQ", "webrtc_answer", tViewer, "Viewer")
	got := strings.TrimPrefix(buf.String(), before)
	if !strings.Contains(got, "refused (the key was used by another sender in the last hour)") {
		t.Fatalf("member took the owner's freed key; log: %s", got)
	}
	if strings.Contains(got, "Handling offer") && strings.Contains(got, "Created") {
		t.Fatal("member session created")
	}
	before = buf.String()
	h.HandleOffer("v=0\r\n", "OWNER-REQ", "webrtc_answer", tOwner, "Owner")
	if got := strings.TrimPrefix(buf.String(), before); strings.Contains(got, "refused") {
		t.Fatalf("owner's repeated offer refused: %s", got)
	}
	h.HandleOffer("v=0\r\n", "VIEWER-REQ", "webrtc_answer", tViewer, "Viewer")
	h.CloseSession("VIEWER-REQ")
	before = buf.String()
	h.HandleOffer("v=0\r\n", "VIEWER-REQ", "webrtc_answer", tViewer, "Viewer")
	if got := strings.TrimPrefix(buf.String(), before); strings.Contains(got, "refused") {
		t.Fatalf("viewer's repeated offer on own key refused: %s", got)
	}
	sessionKeyOwners.Lock()
	r := sessionKeyOwners.m["OWNER-REQ"]
	r.at = time.Now().Add(-2 * time.Hour)
	sessionKeyOwners.m["OWNER-REQ"] = r
	sessionKeyOwners.Unlock()
	h.CloseSession("OWNER-REQ")
	before = buf.String()
	h.HandleOffer("v=0\r\n", "OWNER-REQ", "webrtc_answer", tViewer, "Viewer")
	if got := strings.TrimPrefix(buf.String(), before); strings.Contains(got, "refused") {
		t.Fatalf("entry older than an hour still holds the key: %s", got)
	}
}

// Checks that a session key held by a lower role is taken over by a higher role.
func TestKeyTakeoverByRankAfterRestart(t *testing.T) {
	t.Setenv("PLYPOD_SHADOW_USERS", writeShadow(t, shadowJSON))
	resetSessionKeyOwners()
	t.Cleanup(resetSessionKeyOwners)
	h := newTestHandler(t)
	squat := putSession(t, h, "OWNER-REQ", tViewer, true)
	buf := captureLog(t)
	h.HandleOffer("v=0\r\n", "OWNER-REQ", "webrtc_answer", tStrange, "Stranger")
	if cur, _ := keyHolder(h, "OWNER-REQ"); cur != squat {
		t.Fatal("member of the same rank took another user's key")
	}
	h.HandleOffer("v=0\r\n", "OWNER-REQ", "webrtc_answer", tOwner, "Owner")
	if cur, _ := keyHolder(h, "OWNER-REQ"); cur == squat {
		t.Fatalf("owner did not get the key back; log: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "taken over by a higher role (3 > 0)") {
		t.Fatalf("no key takeover log line: %s", buf.String())
	}
	before := buf.String()
	h.HandleOffer("v=0\r\n", "OWNER-REQ", "webrtc_answer", tAdmin, "Admin")
	if got := strings.TrimPrefix(buf.String(), before); !strings.Contains(got, "refused") {
		t.Fatalf("admin took the owner's key: %s", got)
	}
	t.Setenv("PLYPOD_SESSION_BIND", "off")
	before = buf.String()
	h.HandleOffer("v=0\r\n", "OWNER-REQ", "webrtc_answer", tStrange, "Stranger")
	if got := strings.TrimPrefix(buf.String(), before); strings.Contains(got, "refused") {
		t.Fatalf("BIND=off: refused: %s", got)
	}
}

// Checks that /api/system/sessions returns a role-filtered session list.
func TestSessionsEndpointUsesBusyListFor(t *testing.T) {
	src, err := os.ReadFile("proxy.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "sessions := busyListFor(all, p.senderEmail)") || !strings.Contains(string(src), "all := p.handler.ListSessions()") {
		t.Fatal("proxy.go handleSessionsEndpoint does not filter the list")
	}
	if !strings.Contains(string(src), `"used":         len(all),`) {
		t.Fatal("proxy.go handleSessionsEndpoint does not report actual usage in used")
	}
	t.Setenv("PLYPOD_SHADOW_USERS", writeShadow(t, shadowJSON))
	list := []SessionInfo{{ID: "o", Email: tOwner}, {ID: "v1", Email: tViewer}, {ID: "a", Email: tAdmin}, {ID: "v2", Email: tViewer}}
	setGuard(t, "on")
	if got := busyListFor(list, tViewer); len(got) != 2 || got[0].ID != "v1" || got[1].ID != "v2" {
		t.Fatalf("on viewer: %+v", got)
	}
	if got := busyListFor(list, tAdmin); len(got) != 3 {
		t.Fatalf("on admin: %+v", got)
	}
	setGuard(t, "dry")
	if got := busyListFor(list, tViewer); len(got) != 4 {
		t.Fatalf("dry viewer: %+v", got)
	}
}

// Checks that a refused signal is not stored in the dedup memory.
func TestForgedNotRememberedByDedup(t *testing.T) {
	signalSeenOnce.Do(func() {})
	prev := signalSeen
	signalSeen = openSignalSeen(filepath.Join(t.TempDir(), signalSeenFile), true, time.Now)
	t.Cleanup(func() { signalSeen = prev })
	h := newTestHandler(t)
	a := h.agent
	pl := []byte(`{"type":"offer","sdp":"v=0\r\nforged","sender":{"email":"viewer@example.com"},"Sender":{"email":"owner@example.com"}}`)
	msg := SignalMessage{Type: "webrtc_offer", ReqID: "forged-1", Payload: pl}
	a.handleMessage(msg)
	if signalRepeat(msg) {
		t.Fatal("refused offer was stored in the dedup memory")
	}
}

// Checks that requests without a sender email are forwarded as "unknown".
func TestProxyNoSenderIsUnknownNotLocal(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	fl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		mu.Lock()
		seen = append(seen, r.Header.Get("X-WebRTC-Auth"))
		mu.Unlock()
		w.WriteHeader(200)
	}))
	defer fl.Close()
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	dc, err := pc.CreateDataChannel("plypod_ctrl", nil)
	if err != nil {
		t.Fatal(err)
	}
	p := NewProxy(fl.URL, "dev")
	p.SetSenderEmail("")
	p.mu.Lock()
	p.pending["r1"] = &pendingReq{method: "GET", path: "/api/x", headers: map[string]string{}, createdAt: time.Now(), lastActivityAt: time.Now()}
	p.mu.Unlock()
	p.execute(dc, "r1")
	pr, pw := io.Pipe()
	go func() { pw.Write(bytes.Repeat([]byte("a"), 10)); pw.Close() }()
	p.executePipe(dc, "r2", &pendingReq{method: "POST", path: "/api/y", headers: map[string]string{}, createdAt: time.Now(), lastActivityAt: time.Now()}, pr, pr)
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || seen[0] != "unknown" || seen[1] != "unknown" {
		t.Fatalf("X-WebRTC-Auth without email: %q, want [unknown unknown]", seen)
	}
}

// Checks that session key memory stays fresh while the session is alive.
func TestKeyMemoryCountsFromSessionEnd(t *testing.T) {
	t.Setenv("PLYPOD_SHADOW_USERS", writeShadow(t, shadowJSON))
	resetSessionKeyOwners()
	t.Cleanup(resetSessionKeyOwners)
	h := newTestHandler(t)
	buf := captureLog(t)
	rememberSessionKey("LONG-TAB", tOwner, 3)
	sessionKeyOwners.Lock()
	r := sessionKeyOwners.m["LONG-TAB"]
	r.at = time.Now().Add(-2 * time.Hour) // last offer two hours ago
	sessionKeyOwners.m["LONG-TAB"] = r
	sessionKeyOwners.Unlock()
	putSession(t, h, "LONG-TAB", tOwner, false)
	h.mu.Lock()
	touchLiveSessionKeys(h.sessions) // cleanup pass while the session is alive
	delete(h.sessions, "LONG-TAB")   // session ended
	h.mu.Unlock()
	before := buf.String()
	h.HandleOffer("v=0\r\n", "LONG-TAB", "webrtc_answer", tViewer, "Viewer")
	if got := strings.TrimPrefix(buf.String(), before); !strings.Contains(got, "refused (the key was used by another sender in the last hour)") {
		t.Fatalf("member took the key of the owner's long-lived tab: %s", got)
	}
}

// Checks the busy session list shown to an admin in each guard mode.
func TestBusyListAdminWithoutOwnerSessions(t *testing.T) {
	t.Setenv("PLYPOD_SHADOW_USERS", writeShadow(t, shadowJSON))
	list := []SessionInfo{{ID: "o1", Email: tOwner}, {ID: "l1", Email: tLegacy}, {ID: "v1", Email: tViewer}, {ID: "a1", Email: tAdmin}}
	setGuard(t, "on")
	got := busyListFor(list, tAdmin)
	ids := map[string]bool{}
	for _, s := range got {
		ids[s.ID] = true
	}
	if ids["o1"] || ids["l1"] || !ids["v1"] || !ids["a1"] {
		t.Fatalf("admin with guard on: %v", ids)
	}
	if len(busyListFor(list, tOwner)) != 4 {
		t.Fatal("owner should see all sessions")
	}
	setGuard(t, "dry")
	if len(busyListFor(list, tAdmin)) != 4 {
		t.Fatal("dry: list should be unfiltered")
	}
}
