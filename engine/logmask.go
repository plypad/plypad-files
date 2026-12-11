// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

// Log masking helpers. The log* wrappers mask their argument only in quiet mode.

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// maskEmail masks the local part of an email: "alice@example.com" -> "al***@example.com".
// Strings without '@' are returned unchanged.
func maskEmail(s string) string {
	at := strings.LastIndexByte(s, '@')
	if at < 0 {
		return s
	}
	local := []rune(s[:at])
	keep := 2
	if len(local) <= 3 {
		keep = 1
	}
	if len(local) < keep {
		keep = len(local)
	}
	return string(local[:keep]) + "***" + s[at:]
}

// ipFamily returns the address family of addr instead of the address itself.
func ipFamily(addr string) string {
	if addr == "" {
		return "-"
	}
	if strings.HasSuffix(strings.ToLower(addr), ".local") {
		return "mdns"
	}
	ip := net.ParseIP(addr)
	if ip == nil {
		return "?"
	}
	if ip.To4() != nil {
		return "v4"
	}
	return "v6"
}

// stripQuery returns u without its query string.
func stripQuery(u string) string {
	if i := strings.IndexByte(u, '?'); i >= 0 {
		return u[:i]
	}
	return u
}

// dropURL returns err with the URL of a *url.Error stripped of its query string.
func dropURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s %q: %w", ue.Op, stripQuery(ue.URL), ue.Err)
	}
	return err
}

func logWho(s string) string {
	if agentQuiet {
		return maskEmail(s)
	}
	return s
}

func logAddr(addr string) string {
	if agentQuiet {
		return ipFamily(addr)
	}
	return addr
}

// logRaw hides raw content such as message or response bodies in quiet mode.
func logRaw(s string) string {
	if agentQuiet {
		return "(quiet)"
	}
	return s
}

func logErr(err error) error {
	if agentQuiet {
		return dropURL(err)
	}
	return err
}
