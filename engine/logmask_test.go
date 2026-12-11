// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

func TestMaskEmail(t *testing.T) {
	cases := map[string]string{
		"alice@example.com":    "al***@example.com",
		"user@example.com":     "us***@example.com",
		"visitor@sharelink":    "vi***@sharelink",
		"abc@x.org":            "a***@x.org",
		"ab@x.org":             "a***@x.org",
		"a@x.org":              "a***@x.org",
		"@x.org":               "***@x.org",
		"νίκος.παππάς@τεστ.ελ": "νί***@τεστ.ελ",
		"a@b@c.com":            "a***@c.com",
		"":                     "",
		"0f1e2d3c-4b5a":        "0f1e2d3c-4b5a",
		"default":              "default",
	}
	for in, want := range cases {
		if got := maskEmail(in); got != want {
			t.Errorf("maskEmail(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIPFamily(t *testing.T) {
	cases := map[string]string{
		"192.168.1.10":     "v4",
		"203.0.113.10":     "v4",
		"2001:db8::1":      "v6",
		"::ffff:192.0.2.4": "v4",
		"":                 "-",
		"abcd-1234.local":  "mdns",
		"ABCD.LOCAL":       "mdns",
		"not-an-ip":        "?",
	}
	for in, want := range cases {
		if got := ipFamily(in); got != want {
			t.Errorf("ipFamily(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStripQuery(t *testing.T) {
	in := "https://plypad.com/api/device/sync?device_id=pc-1&device_secret=s3cret"
	if got := stripQuery(in); got != "https://plypad.com/api/device/sync" {
		t.Errorf("stripQuery = %q", got)
	}
	if got := stripQuery("/api/files/list"); got != "/api/files/list" {
		t.Errorf("stripQuery without ? = %q", got)
	}
}

var errCause = errors.New("connection refused")

func secretURLError() error {
	return &url.Error{Op: "Get", URL: "https://plypad.com/api/device/sync?device_id=pc-1&device_secret=s3cret", Err: errCause}
}

func TestDropURL(t *testing.T) {
	got := dropURL(secretURLError())
	s := got.Error()
	if strings.Contains(s, "s3cret") || strings.Contains(s, "?") {
		t.Errorf("dropURL kept the query string: %q", s)
	}
	if s != `Get "https://plypad.com/api/device/sync": connection refused` {
		t.Errorf("dropURL = %q", s)
	}
	if !errors.Is(got, errCause) {
		t.Errorf("dropURL lost the wrapped cause")
	}
	plain := errors.New("status 500: boom")
	if dropURL(plain) != plain {
		t.Errorf("dropURL changed an error without a URL")
	}
}

func TestLogWrappers(t *testing.T) {
	old := agentQuiet
	defer func() { agentQuiet = old }()
	ue := secretURLError()

	agentQuiet = false
	if logWho("alice@example.com") != "alice@example.com" ||
		logAddr("192.168.1.10") != "192.168.1.10" || logRaw("/Files/x.bin") != "/Files/x.bin" || logErr(ue) != ue {
		t.Errorf("verbose mode changed an argument")
	}

	agentQuiet = true
	if logWho("alice@example.com") != "al***@example.com" ||
		logAddr("192.168.1.10") != "v4" || logRaw("/Files/x.bin") != "(quiet)" {
		t.Errorf("quiet mode did not mask")
	}
	if s := logErr(ue).Error(); strings.Contains(s, "s3cret") {
		t.Errorf("quiet mode left the secret in the error: %q", s)
	}
	if logWho("0f1e2d3c-4b5a") != "0f1e2d3c-4b5a" {
		t.Errorf("quiet mode changed a session key without @")
	}
}
