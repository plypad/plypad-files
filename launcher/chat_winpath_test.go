// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"runtime"
	"strings"
)

// windowsOnlyPath reports a Windows-syntax path when not running on Windows.
func windowsOnlyPath(p string) bool {
	return runtime.GOOS != "windows" && (strings.Contains(p, `\`) || strings.Contains(p, "%"))
}
