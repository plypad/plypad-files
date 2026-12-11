// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"net"
	"testing"
)

func TestSkipVirtualSubnet(t *testing.T) {
	cases := []struct {
		goos string
		ip   string
		want bool
	}{
		{"linux", "172.20.10.2", false}, // iPhone hotspot
		{"linux", "172.17.0.1", false},  // docker0 is dropped by name, not by subnet
		{"linux", "192.168.1.10", false},
		{"linux", "10.0.0.5", false},
		{"linux", "172.15.0.1", false},
		{"linux", "192.168.56.1", true},  // VirtualBox host-only
		{"windows", "172.20.10.2", true}, // WSL / Hyper-V range stays filtered off Linux
		{"darwin", "172.17.0.1", true},
		{"windows", "172.32.0.1", false},
		{"windows", "192.168.1.5", false},
	}
	for _, c := range cases {
		if got := skipVirtualSubnet(c.goos, net.ParseIP(c.ip).To4()); got != c.want {
			t.Errorf("skipVirtualSubnet(%q, %s) = %v, want %v", c.goos, c.ip, got, c.want)
		}
	}
}
