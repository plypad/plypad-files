// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build !windows

package main

// applyFolderIcon is a no-op outside Windows.
func applyFolderIcon(dir, folder string) {}
