// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build darwin

package main

/*
#include <sys/xattr.h>
#include <stdlib.h>
*/
import "C"

import (
	"encoding/binary"
	"fmt"
	"os"
	"unsafe"
)

// setFileIcon gives a file its own Finder icon: the .icns goes into the file's
// resource fork as 'icns' id -16455, and the custom-icon flag is set in its FinderInfo.
func setFileIcon(target, iconPath string) {
	icns, err := os.ReadFile(iconPath)
	if err != nil || len(icns) == 0 {
		fatal(fmt.Errorf("cannot read %s", iconPath))
	}
	if err := os.WriteFile(target+"/..namedfork/rsrc", resourceFork(icns), 0o644); err != nil {
		fatal(err)
	}
	setCustomIconFlag(target)
}

// setCustomIconFlag sets the custom-icon Finder flag of a file or folder, keeping the
// rest of its FinderInfo. On a volume's root folder it makes Finder use .VolumeIcon.icns.
func setCustomIconFlag(path string) {
	const attr, infoLen, flagsAt, hasCustomIcon = "com.apple.FinderInfo", 32, 8, 0x0400
	info := make([]byte, infoLen)
	cp, cn := C.CString(path), C.CString(attr)
	defer C.free(unsafe.Pointer(cp))
	defer C.free(unsafe.Pointer(cn))
	if C.getxattr(cp, cn, unsafe.Pointer(&info[0]), infoLen, 0, 0) != infoLen {
		clear(info)
	}
	flags := binary.BigEndian.Uint16(info[flagsAt:])
	binary.BigEndian.PutUint16(info[flagsAt:], flags|hasCustomIcon)
	if C.setxattr(cp, cn, unsafe.Pointer(&info[0]), infoLen, 0, 0) != 0 {
		fatal(fmt.Errorf("cannot set the Finder flags of %s", path))
	}
}

// resourceFork wraps an .icns in a resource fork that holds one resource:
// 'icns' with id -16455 (the custom icon). All fields are big-endian.
func resourceFork(icns []byte) []byte {
	const (
		headerLen   = 256
		typeListOff = 28
		typeListLen = 10
		refListRel  = 10
		refListLen  = 12
	)
	dataLen := 4 + len(icns)
	mapLen := typeListOff + typeListLen + refListLen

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
	copy(t[2:], "icns")
	binary.BigEndian.PutUint16(t[8:], refListRel)

	r := t[refListRel:]
	id := int16(-16455)
	binary.BigEndian.PutUint16(r[0:], uint16(id))
	binary.BigEndian.PutUint16(r[2:], 0xFFFF)
	return buf
}
