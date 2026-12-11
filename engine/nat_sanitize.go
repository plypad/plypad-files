// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

// Filters inconsistent IPv4 server-reflexive candidates from outgoing SDP answers.

import (
	"log"
	"net"
	"os"
	"sort"
	"strings"
)

// sanitizeSDPCandidates keeps IPv4 srflx candidates from a single public address and drops the rest.
func sanitizeSDPCandidates(sdp string) string {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("PLYPOD_V4_SRFLX")))
	if mode == "on" {
		return sdp
	}

	lines := strings.Split(sdp, "\n")

	ipCount := map[string]int{}
	for _, l := range lines {
		if ip, ok := srflxV4Addr(l); ok {
			ipCount[ip]++
		}
	}
	if len(ipCount) < 2 {
		return sdp
	}

	majority := ""
	for ip, n := range ipCount {
		if majority == "" || n > ipCount[majority] || (n == ipCount[majority] && ip < majority) {
			majority = ip
		}
	}

	keepIP := majority

	out := make([]string, 0, len(lines))
	removed := 0
	for _, l := range lines {
		if ip, ok := srflxV4Addr(l); ok && ip != keepIP {
			removed++
			continue
		}
		out = append(out, l)
	}

	ips := make([]string, 0, len(ipCount))
	for ip := range ipCount {
		ips = append(ips, ip)
	}
	sort.Strings(ips)
	log.Printf("[NAT] dual-WAN detected (v4 srflx IPs=%v) — mode=%s kept WAN %s, suppressed %d srflx (set PLYPOD_V4_SRFLX=on to disable)", ips, mode, keepIP, removed)
	return strings.Join(out, "\n")
}

// srflxV4Addr returns the IPv4 address of an SDP srflx candidate line, or ("", false).
func srflxV4Addr(line string) (string, bool) {
	if !strings.HasPrefix(line, "a=candidate:") || !strings.Contains(line, " typ srflx") {
		return "", false
	}
	f := strings.Fields(line)
	if len(f) < 8 {
		return "", false
	}
	ip := net.ParseIP(f[4])
	if ip == nil || ip.To4() == nil {
		return "", false
	}
	return f[4], true
}
