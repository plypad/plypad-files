// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build !windows && !linux

package main

// alreadyRunning is a no-op on this platform.
func alreadyRunning() bool { return false }
