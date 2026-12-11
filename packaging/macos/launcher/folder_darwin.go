// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build darwin

// Finder icon for the shared folder. Replaces folder_other.go in the macOS build.
package main

/*
#include <sys/xattr.h>
#include <stdlib.h>
*/
import "C"

import (
	_ "embed"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"unsafe"
)

// folderIcns is the app icon, written by the macOS build.
//
//go:embed plypad.icns
var folderIcns []byte

const (
	finderInfoAttr  = "com.apple.FinderInfo"
	finderInfoLen   = 32
	finderFlagsAt   = 8
	hasCustomIcon   = 0x0400
	isInvisible     = 0x4000
	customIconResID = -16455
)

// applyFolderIcon gives the shared folder the Plypad icon in Finder: the icon goes
// into the resource fork of a hidden "Icon\r" file inside the folder. Best-effort.
func applyFolderIcon(dir, folder string) {
	if folder == "" || len(folderIcns) == 0 {
		return
	}
	if fi, err := os.Stat(folder); err != nil || !fi.IsDir() {
		return
	}
	icon := filepath.Join(folder, "Icon\r")
	fork := resourceFork(folderIcns)
	if st, err := os.Stat(icon + "/..namedfork/rsrc"); err != nil || st.Size() != int64(len(fork)) {
		if f, err := os.OpenFile(icon, os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			f.Close()
		}
		if err := os.WriteFile(icon+"/..namedfork/rsrc", fork, 0o644); err != nil {
			logLine(dir, "folder icon: "+err.Error())
			return
		}
	}
	if err := setFinderFlag(icon, isInvisible); err != nil {
		logLine(dir, "folder icon: "+err.Error())
	}
	if err := setFinderFlag(folder, hasCustomIcon); err != nil {
		logLine(dir, "folder icon: "+err.Error())
	}
}

// setFinderFlag sets a Finder flag, keeping the rest of the FinderInfo.
func setFinderFlag(path string, flag uint16) error {
	info := make([]byte, finderInfoLen)
	cp, cn := C.CString(path), C.CString(finderInfoAttr)
	defer C.free(unsafe.Pointer(cp))
	defer C.free(unsafe.Pointer(cn))
	if C.getxattr(cp, cn, unsafe.Pointer(&info[0]), finderInfoLen, 0, 0) != finderInfoLen {
		clear(info)
	}
	cur := binary.BigEndian.Uint16(info[finderFlagsAt:])
	if cur&flag == flag {
		return nil
	}
	binary.BigEndian.PutUint16(info[finderFlagsAt:], cur|flag)
	if C.setxattr(cp, cn, unsafe.Pointer(&info[0]), finderInfoLen, 0, 0) != 0 {
		return errors.New("cannot set Finder flags on " + filepath.Base(path))
	}
	return nil
}

// resourceFork wraps an .icns in a resource fork that holds one resource:
// 'icns' with id -16455 (the custom icon). All fields are big-endian.
func resourceFork(icns []byte) []byte {
	const (
		headerLen   = 256
		typeListOff = 28
		typeListLen = 10 // count + one type entry
		refListRel  = 10 // reference list, from the start of the type list
		refListLen  = 12 // one reference entry
	)
	dataLen := 4 + len(icns)
	mapLen := typeListOff + typeListLen + refListLen // no name list

	buf := make([]byte, headerLen+dataLen+mapLen)
	binary.BigEndian.PutUint32(buf[0:], headerLen)
	binary.BigEndian.PutUint32(buf[4:], uint32(headerLen+dataLen))
	binary.BigEndian.PutUint32(buf[8:], uint32(dataLen))
	binary.BigEndian.PutUint32(buf[12:], uint32(mapLen))

	d := buf[headerLen:]
	binary.BigEndian.PutUint32(d[0:], uint32(len(icns)))
	copy(d[4:], icns)

	m := buf[headerLen+dataLen:]
	binary.BigEndian.PutUint16(m[24:], typeListOff)
	binary.BigEndian.PutUint16(m[26:], uint16(mapLen))

	t := m[typeListOff:]
	binary.BigEndian.PutUint16(t[0:], 0) // types - 1
	copy(t[2:], "icns")
	binary.BigEndian.PutUint16(t[6:], 0) // references - 1
	binary.BigEndian.PutUint16(t[8:], refListRel)

	r := t[refListRel:]
	id := int16(customIconResID)
	binary.BigEndian.PutUint16(r[0:], uint16(id))
	binary.BigEndian.PutUint16(r[2:], 0xFFFF) // no name
	return buf
}
