// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

// Tests for session close permissions and sender binding of additional connections.

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v3"
)

const (
	tOwner   = "owner@example.com"
	tAdmin   = "admin@example.com"
	tViewer  = "viewer@example.com"
	tLegacy  = "legacy@example.com" // no role field, admin scope
	tStrange = "stranger@example.com"
)

func writeShadow(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "shadow_users.json")
	if err := os.WriteFile(p, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	return p
}

const shadowJSON = `{"acl_version": 7, "users": [
 {"email": "owner@example.com", "role": "owner", "scopes": ["files:read","files:write","files:delete","admin"]},
 {"email": "admin@example.com", "role": "admin", "scopes": ["files:read","files:write","files:delete"]},
 {"email": "viewer@example.com", "role": "viewer", "scopes": ["files:read"]},
 {"email": "legacy@example.com", "scopes": ["files:read","admin"]},
 {"email": "broken@example.com", "role": null, "scopes": null}
]}`

func newTestHandler(t *testing.T) *WebRTCHandler {
	t.Helper()
	cfg := Config{LocalURL: "http://127.0.0.1:9", DeviceID: "test-device"} // port 9: local server unreachable
	a := &Agent{cfg: cfg, client: &http.Client{Timeout: 2 * time.Second}}
	h := NewWebRTCHandler(cfg, a)
	a.handler = h
	return h
}

// putSession registers a session for the given sender; withPC creates a real (unconnected) peer connection.
func putSession(t *testing.T, h *WebRTCHandler, id, email string, withPC bool) *Session {
	t.Helper()
	p := NewProxy(h.cfg.LocalURL, h.cfg.DeviceID)
	p.SetHandler(h)
	p.SetSenderEmail(email)
	s := &Session{id: id, proxy: p, createdAt: time.Now(), lastActivity: time.Now()}
	if withPC {
		pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			t.Fatal(err)
		}
		s.pc = pc
		t.Cleanup(func() { pc.Close() })
	}
	h.mu.Lock()
	h.sessions[id] = s
	h.mu.Unlock()
	t.Cleanup(func() { h.mu.Lock(); delete(h.sessions, id); h.mu.Unlock() })
	return s
}

func TestShadowRole(t *testing.T) {
	t.Setenv("PLYPOD_SHADOW_USERS", writeShadow(t, shadowJSON))
	cases := map[string]string{tOwner: "owner", tAdmin: "admin", tViewer: "", tLegacy: "owner",
		"broken@example.com": "", tStrange: "", "": "", shareVisitorEmail: ""}
	for email, want := range cases {
		got, known := shadowRole(email)
		if got != want || !known {
			t.Errorf("shadowRole(%q) = %q,%v; want %q,true", email, got, known, want)
		}
	}
	t.Setenv("PLYPOD_SHADOW_USERS", filepath.Join(t.TempDir(), "missing.json"))
	if r, known := shadowRole(tOwner); r != "" || known {
		t.Errorf("missing file: %q,%v", r, known)
	}
	t.Setenv("PLYPOD_SHADOW_USERS", writeShadow(t, `{"users": [ {"email": "owner@exa`))
	if r, known := shadowRole(tOwner); r != "" || known {
		t.Errorf("truncated file: %q,%v", r, known)
	}
}

// Matrix: mode x requester x target session.
func TestMayCloseSessionMatrix(t *testing.T) {
	h := newTestHandler(t)
	shadow := writeShadow(t, shadowJSON)
	putSession(t, h, "s-owner", tOwner, false)
	putSession(t, h, "s-viewer", tViewer, false)
	putSession(t, h, "s-visitor", shareVisitorEmail, false)

	type c struct {
		mode, requester, target string
		want                    bool
	}
	cases := []c{
		{"on", tOwner, "s-viewer", true},
		{"on", tAdmin, "s-owner", false},
		{"on", tAdmin, "s-viewer", true},
		{"dry", tAdmin, "s-owner", true},
		{"on", tLegacy, "s-viewer", true},
		{"on", tViewer, "s-owner", false},
		{"on", tViewer, "s-viewer", true},
		{"on", tStrange, "s-owner", false},
		{"on", "", "s-owner", false},
		{"on", "local", "s-owner", false},
		{"on", shareVisitorEmail, "s-owner", false},
		{"on", shareVisitorEmail, "s-visitor", false},
		{"on", tViewer, "no-such-session", true},
		{"dry", tViewer, "s-owner", true},
		{"<unset>", tViewer, "s-owner", true},
		{"off", tViewer, "s-owner", true},
		{"", tViewer, "s-owner", false},
		{"garbage", tViewer, "s-owner", false},
		{" ON ", tViewer, "s-owner", false},
		{"enforce", tAdmin, "s-viewer", true},
		{"enforce", tAdmin, "s-owner", false},
		{"dry", shareVisitorEmail, "s-owner", false},
		{"off", shareVisitorEmail, "s-owner", false},
		{"<unset>", shareVisitorEmail, "s-owner", false},
		{"on", "unknown", "s-owner", false},
	}
	for _, cc := range cases {
		t.Setenv("PLYPOD_SHADOW_USERS", shadow)
		setGuard(t, cc.mode)
		if got := h.MayCloseSession(cc.target, cc.requester); got != cc.want {
			t.Errorf("mode=%q requester=%q target=%q: got %v want %v", cc.mode, cc.requester, cc.target, got, cc.want)
		}
	}
}

// Role checks work without the local server or a valid roles file and add no noticeable delay.
func TestMayCloseSessionNoServerNoDelay(t *testing.T) {
	h := newTestHandler(t)
	putSession(t, h, "s-owner", tOwner, false)
	putSession(t, h, "s-viewer", tViewer, false)

	t.Setenv("PLYPOD_SHADOW_USERS", writeShadow(t, shadowJSON))
	t.Setenv("PLYPOD_SCOPE_GUARD", "on")
	start := time.Now()
	if !h.MayCloseSession("s-viewer", tOwner) {
		t.Fatal("owner cannot close another user's session while the local server is down")
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("check took %v", d)
	}

	for _, body := range []string{"", `{"users": [`} {
		if body == "" {
			t.Setenv("PLYPOD_SHADOW_USERS", filepath.Join(t.TempDir(), "missing.json"))
		} else {
			t.Setenv("PLYPOD_SHADOW_USERS", writeShadow(t, body))
		}
		t.Setenv("PLYPOD_SCOPE_GUARD", "on")
		if h.MayCloseSession("s-owner", tViewer) {
			t.Errorf("file %q: another user's session closed without a role", body)
		}
		if !h.MayCloseSession("s-owner", tOwner) {
			t.Errorf("file %q: own session cannot be closed", body)
		}
		for _, mode := range []string{"dry", "<unset>"} {
			setGuard(t, mode)
			start := time.Now()
			if !h.MayCloseSession("s-owner", tViewer) {
				t.Errorf("mode=%q file %q: behavior changed", mode, body)
			}
			if d := time.Since(start); d > 50*time.Millisecond {
				t.Errorf("mode=%q: delay %v", mode, d)
			}
		}
	}
}

// session_disconnect signal through handleMessage, by role.
func TestSessionDisconnectSignalByRole(t *testing.T) {
	t.Setenv("PLYPOD_SIGNAL_DEDUP", "off")
	t.Setenv("PLYPOD_SHADOW_USERS", writeShadow(t, shadowJSON))
	h := newTestHandler(t)
	a := h.agent
	send := func(id, from string) {
		pl, _ := json.Marshal(map[string]interface{}{"id": id, "sender": map[string]string{"email": from, "name": "X"}})
		a.handleMessage(SignalMessage{Type: "session_disconnect", Payload: pl})
	}
	exists := func(id string) bool { h.mu.Lock(); defer h.mu.Unlock(); _, ok := h.sessions[id]; return ok }

	t.Setenv("PLYPOD_SCOPE_GUARD", "on")
	putSession(t, h, "victim", tOwner, false)
	send("victim", tViewer)
	if !exists("victim") {
		t.Fatal("on: viewer closed the owner's session via signal")
	}
	send("victim", shareVisitorEmail)
	if !exists("victim") {
		t.Fatal("on: share link visitor closed the owner's session")
	}
	send("victim", tAdmin)
	if !exists("victim") {
		t.Fatal("on: admin closed the owner's session")
	}
	putSession(t, h, "victim-v", tViewer, false)
	send("victim-v", tAdmin)
	if exists("victim-v") {
		t.Fatal("on: admin could not close a viewer's session")
	}
	putSession(t, h, "mine", tViewer, false)
	send("mine", tViewer)
	if exists("mine") {
		t.Fatal("on: viewer could not close own session")
	}

	t.Setenv("PLYPOD_SCOPE_GUARD", "dry")
	putSession(t, h, "victim2", tOwner, false)
	send("victim2", tViewer)
	if exists("victim2") {
		t.Fatal("dry: session should have been closed")
	}
}

// /api/system/sessions/disconnect through the proxy, by role.
func TestProxySessionsDisconnectByRole(t *testing.T) {
	t.Setenv("PLYPOD_SHADOW_USERS", writeShadow(t, shadowJSON))
	h := newTestHandler(t)
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	dc, err := pc.CreateDataChannel("plypod_ctrl", nil)
	if err != nil {
		t.Fatal(err)
	}
	exists := func(id string) bool { h.mu.Lock(); defer h.mu.Unlock(); _, ok := h.sessions[id]; return ok }
	viewerSess := putSession(t, h, "v-sess", tViewer, false)
	ownerSess := putSession(t, h, "o-sess", tOwner, false)
	_ = ownerSess

	t.Setenv("PLYPOD_SCOPE_GUARD", "on")
	viewerSess.proxy.handleSessionsEndpoint(dc, "00000000-0000-0000-0000-000000000001", "GET", "/api/system/sessions/disconnect?id=o-sess")
	if !exists("o-sess") {
		t.Fatal("viewer closed the owner's session through the proxy")
	}
	ownerSess.proxy.handleSessionsEndpoint(dc, "00000000-0000-0000-0000-000000000002", "GET", "/api/system/sessions/disconnect?id=v-sess")
	if exists("v-sess") {
		t.Fatal("owner could not close another user's session through the proxy")
	}
}

// Checks that an offer from another sender does not replace an existing session.
func TestHandleOfferForeignSenderDoesNotReplace(t *testing.T) {
	h := newTestHandler(t)
	victim := putSession(t, h, "victim-req", tOwner, true)

	h.HandleOffer("v=0\r\n", "victim-req", "webrtc_answer", tViewer, "Viewer")
	h.mu.Lock()
	cur := h.sessions["victim-req"]
	h.mu.Unlock()
	if cur != victim {
		t.Fatal("offer from another sender replaced the owner's session")
	}
	if victim.pc.ConnectionState() == webrtc.PeerConnectionStateClosed {
		t.Fatal("offer from another sender closed the owner's connection")
	}

	h.HandleOffer("v=0\r\n", "victim-req", "webrtc_answer", shareVisitorEmail, "Public Visitor")
	h.mu.Lock()
	cur = h.sessions["victim-req"]
	h.mu.Unlock()
	if cur != victim {
		t.Fatal("share link visitor replaced the owner's session")
	}

	h.HandleOffer("v=0\r\n", "victim-req", "webrtc_answer", tOwner, "Owner")
	h.mu.Lock()
	cur = h.sessions["victim-req"]
	h.mu.Unlock()
	if cur == victim {
		t.Fatal("own offer did not replace the session")
	}
}

// Checks that another sender cannot take the key of a closed session.
func TestHandleOfferForeignSenderDoesNotTakeDeadSession(t *testing.T) {
	h := newTestHandler(t)
	victim := putSession(t, h, "dead-req", tOwner, true)
	victim.pc.Close()
	h.HandleOffer("v=0\r\n", "dead-req", "webrtc_answer", tViewer, "Viewer")
	h.mu.Lock()
	cur := h.sessions["dead-req"]
	h.mu.Unlock()
	if cur != victim {
		t.Fatal("another sender took the key of a dead session")
	}
	h.HandleOffer("v=0\r\n", "dead-req", "webrtc_answer", tOwner, "Owner") // stub SDP: the new session fails later
	h.mu.Lock()
	cur = h.sessions["dead-req"]
	h.mu.Unlock()
	if cur == victim {
		t.Fatal("owner's repeated offer did not replace the dead session")
	}
}

func TestHandleOfferBindOffKeepsOldBehaviour(t *testing.T) {
	t.Setenv("PLYPOD_SESSION_BIND", "off")
	h := newTestHandler(t)
	victim := putSession(t, h, "v2-req", tOwner, true)
	h.HandleOffer("v=0\r\n", "v2-req", "webrtc_answer", tViewer, "Viewer")
	h.mu.Lock()
	cur := h.sessions["v2-req"]
	h.mu.Unlock()
	if cur == victim {
		t.Fatal("PLYPOD_SESSION_BIND=off: session should be replaced")
	}
}

// Checks that extra and upgrade connections from another sender are not attached to a session.
func TestAuxAndUpgradeHijackRefused(t *testing.T) {
	h := newTestHandler(t)
	victim := putSession(t, h, "vic", tOwner, true)
	gens := func() (uint64, uint64) { h.mu.Lock(); defer h.mu.Unlock(); return victim.aux[0].gen, victim.pcUp.gen }

	for _, attacker := range []string{tViewer, tAdmin, shareVisitorEmail, "", "local"} {
		h.HandleOfferAux(0, "v=0\r\n", "vic"+auxSuffix(0), attacker)
		h.HandleOfferUp("v=0\r\n", "vic"+upgradeSuffix, attacker)
		if g, u := gens(); g != 0 || u != 0 {
			t.Fatalf("sender %q attached to another user's session (aux gen=%d, up gen=%d)", attacker, g, u)
		}
	}
	h.HandleOfferAux(0, "v=0\r\n", "vic"+auxSuffix(0), tOwner)
	h.HandleOfferAux(2, "v=0\r\n", "vic"+auxSuffix(2), tOwner)
	h.HandleOfferUp("v=0\r\n", "vic"+upgradeSuffix, tOwner)
	h.mu.Lock()
	g0, g2, u := victim.aux[0].gen, victim.aux[2].gen, victim.pcUp.gen
	h.mu.Unlock()
	if g0 != 1 || g2 != 1 || u != 1 {
		t.Fatalf("legitimate aux/up not attached: aux0=%d aux2=%d up=%d", g0, g2, u)
	}
}

func TestAuxBindOffKeepsOldBehaviour(t *testing.T) {
	t.Setenv("PLYPOD_SESSION_BIND", "off")
	h := newTestHandler(t)
	victim := putSession(t, h, "vic2", tOwner, true)
	h.HandleOfferAux(1, "v=0\r\n", "vic2"+auxSuffix(1), tViewer)
	h.mu.Lock()
	g := victim.aux[1].gen
	h.mu.Unlock()
	if g != 1 {
		t.Fatal("PLYPOD_SESSION_BIND=off: aux should attach")
	}
}

func TestSessionAuthzFileIsIsolated(t *testing.T) {
	// session_authz.go must read roles from disk only, without network calls.
	src, err := os.ReadFile("session_authz.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"net/http", "LocalURL", "http.Get", "http.Client"} {
		if strings.Contains(string(src), bad) {
			t.Errorf("session_authz.go contains %q: role must be read from disk only", bad)
		}
	}
}

// Without PLYPOD_SHADOW_USERS the default paths are next to the program.
func TestShadowUsersDefaultPaths(t *testing.T) {
	t.Setenv("PLYPOD_SHADOW_USERS", "")
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	d := filepath.Dir(exe)
	ps := shadowUsersPaths()
	if len(ps) != 2 || ps[0] != filepath.Join(d, "agent", "shadow_users.json") ||
		ps[1] != filepath.Join(filepath.Dir(d), "agent", "shadow_users.json") {
		t.Fatalf("paths: %v", ps)
	}
}

// setGuard sets PLYPOD_SCOPE_GUARD; "<unset>" removes the variable.
func setGuard(t *testing.T, mode string) {
	t.Helper()
	t.Setenv("PLYPOD_SCOPE_GUARD", mode)
	if mode == "<unset>" {
		os.Unsetenv("PLYPOD_SCOPE_GUARD")
	}
}

func TestSessionGuardModeParsing(t *testing.T) {
	cases := map[string]string{"<unset>": "dry", "dry": "dry", "DRY": "dry", "off": "off", "Off": "off", "Off ": "on", " dry": "on",
		"on": "on", "": "on", "1": "on", "true": "on", "enforce": "on"}
	for v, want := range cases {
		setGuard(t, v)
		if got := sessionGuardMode(); got != want {
			t.Errorf("PLYPOD_SCOPE_GUARD=%q: %q, want %q", v, got, want)
		}
	}
}

func TestSessionCloseGuardOff(t *testing.T) {
	h := newTestHandler(t)
	putSession(t, h, "s-owner", tOwner, false)
	t.Setenv("PLYPOD_SHADOW_USERS", filepath.Join(t.TempDir(), "missing.json")) // no roles file
	setGuard(t, "on")
	if h.MayCloseSession("s-owner", tViewer) {
		t.Fatal("on: viewer closes another user's session")
	}
	t.Setenv("PLYPOD_SESSION_CLOSE_GUARD", "off")
	if !h.MayCloseSession("s-owner", tViewer) {
		t.Fatal("PLYPOD_SESSION_CLOSE_GUARD=off: close should be allowed")
	}
	if sessionGuardMode() != "on" {
		t.Fatal("switch must not change the guard mode")
	}
	if h.MayCloseSession("s-owner", shareVisitorEmail) {
		t.Fatal("share link visitor closes a session with role checks disabled")
	}
	t.Setenv("PLYPOD_SESSION_BIND", "off")
	if !h.MayCloseSession("s-owner", shareVisitorEmail) {
		t.Fatal("PLYPOD_SESSION_BIND=off: visitor close should be allowed")
	}
}

// Checks that senders without an email are never treated as the same sender.
func TestSameRealSenderNeedsEmail(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{tOwner, tOwner, true}, {"Owner", "Owner", false}, {"unknown", "unknown", false}, {"", "", false},
		{"local", "local", false}, {shareVisitorEmail, shareVisitorEmail, false}, {"VISITOR@sharelink", "VISITOR@sharelink", false},
		{tOwner, tAdmin, false}} {
		if got := sameRealSender(c.a, c.b); got != c.want {
			t.Errorf("sameRealSender(%q,%q)=%v", c.a, c.b, got)
		}
	}
	h := newTestHandler(t)
	victim := putSession(t, h, "noname", "unknown", true)
	h.HandleOfferAux(0, "v=0\r\n", "noname"+auxSuffix(0), "unknown")
	h.mu.Lock()
	g := victim.aux[0].gen
	h.mu.Unlock()
	if g != 0 {
		t.Fatal("aux attached to a session without email by matching \"unknown\"")
	}
}

// Session IDs in the disconnect query are URL-decoded.
func TestProxyDisconnectEncodedID(t *testing.T) {
	t.Setenv("PLYPOD_SHADOW_USERS", writeShadow(t, shadowJSON))
	setGuard(t, "on")
	h := newTestHandler(t)
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	dc, err := pc.CreateDataChannel("plypod_ctrl", nil)
	if err != nil {
		t.Fatal(err)
	}
	exists := func(id string) bool { h.mu.Lock(); defer h.mu.Unlock(); _, ok := h.sessions[id]; return ok }
	odd := "x');window.__xss=1;// a+b"
	putSession(t, h, odd, tViewer, false)
	ownerSess := putSession(t, h, "o-sess2", tOwner, false)
	// encodeURIComponent leaves ' ( ) as is and encodes ; = / space +
	ownerSess.proxy.handleSessionsEndpoint(dc, "00000000-0000-0000-0000-000000000003", "GET",
		"/api/system/sessions/disconnect?id=x')%3Bwindow.__xss%3D1%3B%2F%2F%20a%2Bb")
	if exists(odd) {
		t.Fatal("session with special characters in id not closed")
	}
	putSession(t, h, "plain-1", tViewer, false)
	ownerSess.proxy.handleSessionsEndpoint(dc, "00000000-0000-0000-0000-000000000004", "GET", "/api/system/sessions/disconnect?id=plain-1")
	if exists("plain-1") {
		t.Fatal("plain id not closed")
	}
	if decodeSessionQueryID("bad%zz") != "bad%zz" {
		t.Fatal("invalid encoding must be left as is")
	}
}

// Checks that a sender without an email gets no owner permissions.
func TestUnwrappedSenderGetsNoOwnerPowers(t *testing.T) {
	t.Setenv("PLYPOD_SHADOW_USERS", writeShadow(t, shadowJSON))
	setGuard(t, "on")
	h := newTestHandler(t)
	putSession(t, h, "owner-sess", tOwner, false)
	for _, who := range []string{"", "unknown", "local"} {
		if !h.MayCloseSession("owner-sess", who) {
			continue
		}
		t.Fatalf("sender %q closed another user's session", who)
	}
	victim := putSession(t, h, "owner-vic", tOwner, true)
	for _, who := range []string{"", "unknown", "local"} {
		h.HandleOfferAux(0, "v=0\r\n", "owner-vic"+auxSuffix(0), who)
		h.HandleOfferUp("v=0\r\n", "owner-vic"+upgradeSuffix, who)
	}
	h.mu.Lock()
	g, u := victim.aux[0].gen, victim.pcUp.gen
	h.mu.Unlock()
	if g != 0 || u != 0 {
		t.Fatalf("sender without email attached aux/up to another user's session (aux=%d up=%d)", g, u)
	}
}
