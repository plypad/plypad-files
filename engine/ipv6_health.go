// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

// IPv6 health probe: when STUN servers stop answering over IPv6, new connections use IPv4 only.

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"log"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v3"
)

const (
	ipv6ProbeFirst   = 5 * time.Second  // first probe after agent start
	ipv6ProbeEvery   = time.Minute      // regular interval
	ipv6ProbeRecheck = 10 * time.Second // recheck after a silent probe
	ipv6ProbeTimeout = 3 * time.Second  // reply timeout per probe
	ipv6ProbeResend  = time.Second      // request resend interval within a probe
	ipv6DeadAfter    = 2                // consecutive silent probes before IPv6 is marked dead
)

// ipv6ProbeTargets are the STUN servers probed over IPv6 (same list as the ICE servers).
var ipv6ProbeTargets = []string{
	"stun.l.google.com:19302",
	"stun1.l.google.com:19302",
	"turn.plypad.com:3478",
}

// ipv6Dead is true while new PeerConnections gather IPv4 candidates only.
var ipv6Dead atomic.Bool

type ipv6ProbeResult int

const (
	ipv6ProbeNA       ipv6ProbeResult = iota // IPv6 unavailable or the probe failed immediately
	ipv6ProbeAnswered                        // at least one server answered over IPv6
	ipv6ProbeSilent                          // requests sent, no answer
)

func (r ipv6ProbeResult) String() string {
	switch r {
	case ipv6ProbeAnswered:
		return "answered"
	case ipv6ProbeSilent:
		return "silent"
	}
	return "n/a"
}

// iceNetworkTypes returns the network types for a new PeerConnection.
func iceNetworkTypes() []webrtc.NetworkType {
	if ipv6Dead.Load() {
		log.Printf("[IPv6] transit dead: this connection gathers IPv4 only")
		return []webrtc.NetworkType{webrtc.NetworkTypeUDP4}
	}
	return []webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeUDP6}
}

func ipv6HealthEnabled() bool {
	return !strings.EqualFold(strings.TrimSpace(os.Getenv("PLYPOD_IPV6_HEALTH")), "off")
}

// ipv6HealthLoop probes IPv6 periodically for the lifetime of the agent.
func ipv6HealthLoop() {
	if !ipv6HealthEnabled() {
		log.Printf("[IPv6] health probe off (PLYPOD_IPV6_HEALTH=off)")
		return
	}
	time.Sleep(ipv6ProbeFirst)
	silent := 0
	for first := true; ; first = false {
		r := probeIPv6(ipv6ProbeTargets, ipv6ProbeTimeout)
		if first {
			log.Printf("[IPv6] health probe: %s", r)
		}
		silent = ipv6HealthStep(r, silent)
		wait := ipv6ProbeEvery
		if r == ipv6ProbeSilent && !ipv6Dead.Load() {
			wait = ipv6ProbeRecheck
		}
		time.Sleep(wait)
	}
}

// ipv6HealthStep applies a probe result and returns the number of consecutive silent probes.
func ipv6HealthStep(r ipv6ProbeResult, silent int) int {
	if r != ipv6ProbeSilent {
		if ipv6Dead.Swap(false) {
			log.Printf("[IPv6] transit back (%s): new connections gather IPv6 again", r)
		}
		return 0
	}
	if silent < ipv6DeadAfter {
		silent++
	}
	if silent >= ipv6DeadAfter && !ipv6Dead.Swap(true) {
		log.Printf("[IPv6] transit dead: no STUN answer over IPv6 in %d probes, new connections gather IPv4 only", silent)
	}
	return silent
}

// probeIPv6 probes targets over IPv6 in parallel.
func probeIPv6(targets []string, timeout time.Duration) ipv6ProbeResult {
	results := make(chan ipv6ProbeResult, len(targets))
	n := 0
	for _, hp := range targets {
		addr, err := net.ResolveUDPAddr("udp6", hp)
		if err != nil {
			continue
		}
		n++
		go func(a *net.UDPAddr) { results <- probeIPv6One(a, timeout) }(addr)
	}
	out := ipv6ProbeNA
	for i := 0; i < n; i++ {
		switch <-results {
		case ipv6ProbeAnswered:
			out = ipv6ProbeAnswered
		case ipv6ProbeSilent:
			if out == ipv6ProbeNA {
				out = ipv6ProbeSilent
			}
		}
	}
	return out
}

// probeIPv6One sends a STUN Binding request to addr, resending it until timeout.
func probeIPv6One(addr *net.UDPAddr, timeout time.Duration) ipv6ProbeResult {
	conn, err := net.ListenUDP("udp6", nil)
	if err != nil {
		return ipv6ProbeNA
	}
	defer conn.Close()

	req := make([]byte, 20) // Binding Request without attributes
	binary.BigEndian.PutUint16(req[0:2], 0x0001)
	binary.BigEndian.PutUint32(req[4:8], 0x2112A442)
	if _, err := rand.Read(req[8:20]); err != nil {
		return ipv6ProbeNA
	}

	buf := make([]byte, 1500)
	deadline := time.Now().Add(timeout)
	for sent := 0; time.Now().Before(deadline); sent++ {
		if _, err := conn.WriteToUDP(req, addr); err != nil && sent == 0 {
			return ipv6ProbeNA
		}
		end := time.Now().Add(ipv6ProbeResend)
		if end.After(deadline) {
			end = deadline
		}
		_ = conn.SetReadDeadline(end)
		for {
			n, _, err := conn.ReadFromUDP(buf)
			if err != nil {
				var ne net.Error
				if errors.As(err, &ne) && ne.Timeout() {
					break // resend or end of probe
				}
				return ipv6ProbeNA
			}
			if isSTUNBindingReply(buf[:n], req[8:20]) {
				return ipv6ProbeAnswered
			}
		}
	}
	return ipv6ProbeSilent
}

// isSTUNBindingReply reports whether b is a Binding success or error response with transaction ID txid.
func isSTUNBindingReply(b, txid []byte) bool {
	if len(b) < 20 || binary.BigEndian.Uint32(b[4:8]) != 0x2112A442 || !bytes.Equal(b[8:20], txid) {
		return false
	}
	t := binary.BigEndian.Uint16(b[0:2])
	return t == 0x0101 || t == 0x0111
}
