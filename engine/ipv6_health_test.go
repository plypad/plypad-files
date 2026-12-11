// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"encoding/binary"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v3"
)

// fakeSTUN6 starts a UDP STUN responder on [::1]. mode: "answer" replies with Binding Success,
// "silent" never replies, "wrongtx" replies with a different transaction ID.
func fakeSTUN6(t *testing.T, mode string) string {
	t.Helper()
	conn, err := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6loopback})
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if mode == "silent" || n < 20 {
				continue
			}
			resp := make([]byte, 20)
			binary.BigEndian.PutUint16(resp[0:2], 0x0101)
			copy(resp[4:20], buf[4:20]) // magic cookie + transaction ID
			if mode == "wrongtx" {
				resp[19] ^= 0xff
			}
			conn.WriteToUDP(resp, from)
		}
	}()
	return conn.LocalAddr().String()
}

func TestIPv6ProbeAnswered(t *testing.T) {
	if r := probeIPv6([]string{fakeSTUN6(t, "answer")}, 500*time.Millisecond); r != ipv6ProbeAnswered {
		t.Fatalf("want answered, got %s", r)
	}
}

func TestIPv6ProbeSilent(t *testing.T) {
	start := time.Now()
	if r := probeIPv6([]string{fakeSTUN6(t, "silent")}, 500*time.Millisecond); r != ipv6ProbeSilent {
		t.Fatalf("want silent, got %s", r)
	}
	if d := time.Since(start); d < 450*time.Millisecond || d > 2*time.Second {
		t.Fatalf("silent probe must wait for its timeout (500 ms), waited %v", d)
	}
}

func TestIPv6ProbeOneAnswerIsEnough(t *testing.T) {
	r := probeIPv6([]string{fakeSTUN6(t, "silent"), fakeSTUN6(t, "answer")}, 500*time.Millisecond)
	if r != ipv6ProbeAnswered {
		t.Fatalf("one answering STUN server means IPv6 is alive, got %s", r)
	}
}

func TestIPv6ProbeWrongTxID(t *testing.T) {
	if r := probeIPv6([]string{fakeSTUN6(t, "wrongtx")}, 500*time.Millisecond); r != ipv6ProbeSilent {
		t.Fatalf("reply with a different transaction ID must not count, got %s", r)
	}
}

func TestIPv6ProbeNA(t *testing.T) {
	// An IPv4 address cannot be probed over udp6.
	if r := probeIPv6([]string{"127.0.0.1:3478"}, 300*time.Millisecond); r != ipv6ProbeNA {
		t.Fatalf("want n/a, got %s", r)
	}
	if r := probeIPv6(nil, 300*time.Millisecond); r != ipv6ProbeNA {
		t.Fatalf("empty list: want n/a, got %s", r)
	}
}

func TestIPv6HealthStep(t *testing.T) {
	ipv6Dead.Store(false)
	defer ipv6Dead.Store(false)

	s := ipv6HealthStep(ipv6ProbeSilent, 0)
	if s != 1 || ipv6Dead.Load() {
		t.Fatalf("one silent probe is not dead yet: s=%d dead=%v", s, ipv6Dead.Load())
	}
	s = ipv6HealthStep(ipv6ProbeSilent, s)
	if !ipv6Dead.Load() {
		t.Fatal("two silent probes in a row mean dead")
	}
	s = ipv6HealthStep(ipv6ProbeSilent, s)
	if s != ipv6DeadAfter || !ipv6Dead.Load() {
		t.Fatalf("silent probe while dead: stays dead, counter does not grow, s=%d", s)
	}
	s = ipv6HealthStep(ipv6ProbeAnswered, s)
	if s != 0 || ipv6Dead.Load() {
		t.Fatalf("answer means alive, counter 0: s=%d dead=%v", s, ipv6Dead.Load())
	}
	// silent probes must be consecutive: n/a in between resets the counter
	s = ipv6HealthStep(ipv6ProbeSilent, s)
	s = ipv6HealthStep(ipv6ProbeNA, s)
	s = ipv6HealthStep(ipv6ProbeSilent, s)
	if s != 1 || ipv6Dead.Load() {
		t.Fatalf("silent, n/a, silent: still alive, s=%d dead=%v", s, ipv6Dead.Load())
	}
	// dead, then n/a: back to alive
	s = ipv6HealthStep(ipv6ProbeSilent, s)
	if !ipv6Dead.Load() {
		t.Fatal("want dead")
	}
	if s = ipv6HealthStep(ipv6ProbeNA, s); s != 0 || ipv6Dead.Load() {
		t.Fatalf("n/a clears dead: s=%d dead=%v", s, ipv6Dead.Load())
	}
}

func TestIceNetworkTypes(t *testing.T) {
	ipv6Dead.Store(false)
	defer ipv6Dead.Store(false)

	got := iceNetworkTypes()
	if len(got) != 2 || got[0] != webrtc.NetworkTypeUDP4 || got[1] != webrtc.NetworkTypeUDP6 {
		t.Fatalf("alive: want UDP4, UDP6 in this order, got %v", got)
	}
	ipv6Dead.Store(true)
	got = iceNetworkTypes()
	if len(got) != 1 || got[0] != webrtc.NetworkTypeUDP4 {
		t.Fatalf("dead: want only UDP4, got %v", got)
	}
}

func TestIPv6HealthOff(t *testing.T) {
	ipv6Dead.Store(false)
	for _, v := range []string{"off", "OFF", " off "} {
		t.Setenv("PLYPOD_IPV6_HEALTH", v)
		done := make(chan struct{})
		go func() { ipv6HealthLoop(); close(done) }()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatalf("PLYPOD_IPV6_HEALTH=%q: loop must exit immediately", v)
		}
		if ipv6Dead.Load() {
			t.Fatalf("PLYPOD_IPV6_HEALTH=%q: state must not change", v)
		}
	}
	for _, v := range []string{"", "on", "auto"} {
		t.Setenv("PLYPOD_IPV6_HEALTH", v)
		if !ipv6HealthEnabled() {
			t.Fatalf("PLYPOD_IPV6_HEALTH=%q: probe should be enabled", v)
		}
	}
}

func TestIPv6ProbeTargetsMatchICEServers(t *testing.T) {
	stunHosts := func(servers []webrtc.ICEServer) string {
		var out []string
		for _, s := range servers {
			for _, u := range s.URLs {
				if strings.HasPrefix(u, "stun:") {
					out = append(out, strings.TrimPrefix(u, "stun:"))
				}
			}
		}
		return strings.Join(out, ",")
	}
	want := strings.Join(ipv6ProbeTargets, ",")
	if got := stunHosts(buildICEServers(Config{})); got != want {
		t.Fatalf("buildICEServers: STUN %q, probe %q: lists differ", got, want)
	}
	if got := stunHosts(buildICEServersSTUNOnly()); got != want {
		t.Fatalf("buildICEServersSTUNOnly: STUN %q, probe %q: lists differ", got, want)
	}
}
