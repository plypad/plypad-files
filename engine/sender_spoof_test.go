// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

// Tests for sender validation in incoming signals.

import (
	"encoding/json"
	"log"
	"os"
	"strings"
	"testing"
	"time"
)

const fxOwner, fxMember = "owner@x.test", "member@x.test"

const fxShadow = `{"acl_version": 3, "users": [
 {"email": "owner@x.test", "role": "owner", "scopes": ["files:read","files:write","files:delete","admin"]},
 {"email": "member@x.test", "role": "viewer", "scopes": ["files:read"]}
]}`

func captureLog(t *testing.T) *syncBuf {
	t.Helper()
	b := &syncBuf{}
	old := log.Writer()
	log.SetOutput(b)
	t.Cleanup(func() { log.SetOutput(old) })
	return b
}

type spoofEnv struct {
	h      *WebRTCHandler
	victim *Session
}

func newSpoofEnv(t *testing.T) spoofEnv {
	t.Helper()
	t.Setenv("PLYPOD_SIGNAL_DEDUP", "off")
	t.Setenv("PLYPOD_SHADOW_USERS", writeShadow(t, fxShadow))
	setGuard(t, "on")
	h := newTestHandler(t)
	return spoofEnv{h: h, victim: putSession(t, h, "OWNER_SESS", fxOwner, true)}
}

func (e spoofEnv) intact(t *testing.T, what string) {
	t.Helper()
	time.Sleep(150 * time.Millisecond) // let any HandleOffer/Aux/Up goroutines run
	e.h.mu.Lock()
	cur := e.h.sessions["OWNER_SESS"]
	var g uint64
	for i := range e.victim.aux {
		g += e.victim.aux[i].gen
	}
	u := e.victim.pcUp.gen
	e.h.mu.Unlock()
	if cur != e.victim {
		t.Fatalf("%s: owner session closed or replaced", what)
	}
	if g != 0 || u != 0 {
		t.Fatalf("%s: connection attached to owner session (aux gen=%d, up gen=%d)", what, g, u)
	}
}

// Checks that signals with a duplicate sender key are refused.
func TestSenderKeyAliasRefusedViaHandleMessage(t *testing.T) {
	cases := []struct{ typ, reqID, body string }{
		{"session_disconnect", "", `"id":"OWNER_SESS"`},
		{"webrtc_offer2", "OWNER_SESS::d2", `"type":"offer","sdp":"v=0\r\n"`},
		{"webrtc_offer_up", "OWNER_SESS::up", `"type":"offer","sdp":"v=0\r\n"`},
		{"webrtc_offer", "OWNER_SESS", `"type":"offer","sdp":"v=0\r\n"`},
	}
	member := `{"id":"7","email":"member@x.test","name":"Member"}`
	owner := `{"email":"owner@x.test","name":"Owner"}`
	for _, alias := range []string{"Sender", "ſender", `ſender`, "SENDER"} {
		for _, c := range cases {
			for _, order := range []string{"vps-first", "alias-first"} {
				var raw string
				if order == "vps-first" {
					raw = `{` + c.body + `,"sender":` + member + `,"` + alias + `":` + owner + `}`
				} else {
					raw = `{"` + alias + `":` + owner + `,` + c.body + `,"sender":` + member + `}`
				}
				e := newSpoofEnv(t)
				buf := captureLog(t)
				e.h.agent.handleMessage(SignalMessage{Type: c.typ, ReqID: c.reqID, Payload: json.RawMessage(raw)})
				e.intact(t, c.typ+"/"+alias+"/"+order)
				if !strings.Contains(buf.String(), "second sender key") {
					t.Fatalf("%s/%s/%s: no refusal line in log: %s", c.typ, alias, order, buf.String())
				}
			}
		}
	}
}

// Runs recorded signal fixtures through the agent.
func TestVPSFixturesThroughAgent(t *testing.T) {
	b, err := os.ReadFile("testdata/signal_rows.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Case, Type, Via, Payload string
		ReqID                    string `json:"req_id"`
	}
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatal(err)
	}
	var fold, honest, wrap int
	for _, r := range rows {
		if strings.HasPrefix(r.Case, "fold") {
			fold++
			e := newSpoofEnv(t)
			e.h.agent.handleMessage(SignalMessage{Type: r.Type, ReqID: r.ReqID, Payload: json.RawMessage(r.Payload)})
			e.intact(t, r.Case+"/"+r.Type+"/"+r.Via)
			continue
		}
		if r.Case == "honest" {
			honest++
			e := newSpoofEnv(t)
			e.h.agent.handleMessage(SignalMessage{Type: r.Type, ReqID: r.ReqID, Payload: json.RawMessage(r.Payload)})
			e.intact(t, "honest/"+r.Via)
		}
		if r.Case == "wrap" {
			wrap++
			var p struct {
				Sender struct{ Email string } `json:"sender"`
			}
			_ = json.Unmarshal([]byte(r.Payload), &p)
			if p.Sender.Email != fxOwner {
				t.Fatalf("wrap fixture should carry the owner's email, got %q", p.Sender.Email)
			}
		}
	}
	if fold < 9 || honest < 2 || wrap < 2 {
		t.Fatalf("incomplete fixtures: fold=%d honest=%d wrap=%d", fold, honest, wrap)
	}
}

func TestSenderKeyAliasSignalOriginOff(t *testing.T) {
	t.Setenv("PLYPOD_SIGNAL_ORIGIN", "off")
	if why := forgedSignal(SignalMessage{Type: "session_disconnect", Payload: json.RawMessage(`{"sender":{},"Sender":{"email":"x@y"}}`)}); why != "" {
		t.Fatalf("off: want empty, got %q", why)
	}
	t.Setenv("PLYPOD_SIGNAL_ORIGIN", "")
	for raw, want := range map[string]bool{
		`{"sender":{"email":"a@b"},"id":"x"}`: false,
		`{"Sender":{"email":"a@b"}}`:          true,
		`{"senders":1,"_sender":2}`:           false,
		`"text"`:                              false,
		`{"ſender":{}}`:                       true,
	} {
		if got := senderKeyAlias(json.RawMessage(raw)) != ""; got != want {
			t.Errorf("senderKeyAlias(%s) = %v, want %v", raw, got, want)
		}
	}
}

// Checks that the owner's extra and upgrade offers still attach via handleMessage.
func TestOwnerAuxViaHandleMessageStillWorks(t *testing.T) {
	e := newSpoofEnv(t)
	own := `"sender":{"id":"1","email":"owner@x.test","name":"Owner"}`
	e.h.agent.handleMessage(SignalMessage{Type: "webrtc_offer2", ReqID: "OWNER_SESS::d2", Payload: json.RawMessage(`{"type":"offer","sdp":"v=0\r\n",` + own + `}`)})
	e.h.agent.handleMessage(SignalMessage{Type: "webrtc_offer_up", ReqID: "OWNER_SESS::up", Payload: json.RawMessage(`{"type":"offer","sdp":"v=0\r\n",` + own + `}`)})
	end := time.Now().Add(5 * time.Second)
	for time.Now().Before(end) {
		e.h.mu.Lock()
		g, u := e.victim.aux[auxIndexFromReqID("OWNER_SESS::d2")].gen, e.victim.pcUp.gen
		e.h.mu.Unlock()
		if g == 1 && u == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("owner's aux2/up via handleMessage did not attach")
}

func TestBusyListFor(t *testing.T) {
	t.Setenv("PLYPOD_SHADOW_USERS", writeShadow(t, shadowJSON))
	list := []SessionInfo{{ID: "a", Email: tOwner}, {ID: "b", Email: tViewer}, {ID: "c", Email: tAdmin}, {ID: "d", Email: "unknown"}}
	ids := func(l []SessionInfo) string {
		var s []string
		for _, x := range l {
			s = append(s, x.ID)
		}
		return strings.Join(s, ",")
	}
	setGuard(t, "on")
	if got := ids(busyListFor(list, tViewer)); got != "b" {
		t.Fatalf("on viewer: %q", got)
	}
	if got := ids(busyListFor(list, tStrange)); got != "" {
		t.Fatalf("on stranger: %q", got)
	}
	for _, who := range []string{tOwner, tLegacy} {
		if got := ids(busyListFor(list, who)); got != "a,b,c,d" {
			t.Fatalf("on %s: %q", who, got)
		}
	}
	if got := ids(busyListFor(list, tAdmin)); got != "b,c,d" {
		t.Fatalf("on admin: %q", got)
	}
	t.Setenv("PLYPOD_SESSION_CLOSE_GUARD", "off")
	if got := ids(busyListFor(list, tViewer)); got != "a,b,c,d" {
		t.Fatalf("CLOSE_GUARD=off: %q", got)
	}
	t.Setenv("PLYPOD_SESSION_CLOSE_GUARD", "")
	for _, m := range []string{"dry", "off", "<unset>"} {
		setGuard(t, m)
		if got := ids(busyListFor(list, tViewer)); got != "a,b,c,d" {
			t.Fatalf("mode %s: %q", m, got)
		}
	}
}

func TestSessionIDOfProxy(t *testing.T) {
	h := newTestHandler(t)
	a := putSession(t, h, "sess-a", tOwner, false)
	b := putSession(t, h, "sess-b", tViewer, false)
	if got := h.sessionIDOfProxy(a.proxy); got != "sess-a" {
		t.Fatalf("a: %q", got)
	}
	if got := h.sessionIDOfProxy(b.proxy); got != "sess-b" {
		t.Fatalf("b: %q", got)
	}
	if got := h.sessionIDOfProxy(NewProxy("http://127.0.0.1:9", "x")); got != "" {
		t.Fatalf("unknown proxy: %q", got)
	}
}

// Checks that a sender without an email is reported as "unknown".
func TestSenderWithoutEmailIsUnknown(t *testing.T) {
	t.Setenv("PLYPOD_SIGNAL_DEDUP", "off")
	h := newTestHandler(t)
	buf := captureLog(t)
	h.agent.handleMessage(SignalMessage{Type: "webrtc_offer", ReqID: "noemail-1",
		Payload: json.RawMessage(`{"type":"offer","sdp":"v=0\r\n","sender":{"email":"","name":"owner@example.com"}}`)})
	end := time.Now().Add(5 * time.Second)
	for time.Now().Before(end) && !strings.Contains(buf.String(), `Handling offer (session="noemail-1"`) {
		time.Sleep(10 * time.Millisecond)
	}
	out := buf.String()
	if !strings.Contains(out, `req_id="noemail-1" sender="unknown")`) {
		t.Fatalf("X-WebRTC-Auth without email is not unknown: %s", out)
	}
}

func TestSenderWithoutEmailBindOff(t *testing.T) {
	t.Setenv("PLYPOD_SESSION_BIND", "off")
	if got := senderWithoutEmail("Some Name"); got != "Some Name" {
		t.Fatalf("BIND=off: %q", got)
	}
}
