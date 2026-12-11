// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build windows

package main

import (
	_ "embed"
	"os"
	"path/filepath"
	"syscall"
)

//go:embed winres/plypad.ico
var folderIco []byte

// applyFolderIcon sets the Plypad icon on the shared folder via desktop.ini. Best-effort.
func applyFolderIcon(dir, folder string) {
	if folder == "" {
		return
	}
	ico := filepath.Join(dir, "plypad.ico")
	_ = os.WriteFile(ico, folderIco, 0o644)

	ini := filepath.Join(folder, "desktop.ini")
	body := "[.ShellClassInfo]\r\nIconResource=" + ico + ",0\r\nConfirmFileOp=0\r\n"
	if os.WriteFile(ini, []byte(body), 0o644) != nil {
		return
	}
	// desktop.ini: hidden + system.
	if p, err := syscall.UTF16PtrFromString(ini); err == nil {
		_ = syscall.SetFileAttributes(p, syscall.FILE_ATTRIBUTE_HIDDEN|syscall.FILE_ATTRIBUTE_SYSTEM)
	}
	// Folder: add System, keep existing attributes.
	if p, err := syscall.UTF16PtrFromString(folder); err == nil {
		if attrs, err := syscall.GetFileAttributes(p); err == nil {
			_ = syscall.SetFileAttributes(p, attrs|syscall.FILE_ATTRIBUTE_SYSTEM)
		}
	}
}
