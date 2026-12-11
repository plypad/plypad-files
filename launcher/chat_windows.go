// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build windows

package main

import (
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	ollamaExe              = "ollama.exe"
	engineInstallSupported = true
)

// userEnvVar reads a per-user environment variable from the registry (HKCU\Environment).
func userEnvVar(name string) string {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, err := k.GetStringValue(name)
	if err != nil {
		return ""
	}
	if x, err := registry.ExpandString(v); err == nil {
		return x
	}
	return v
}

// setUserEnvVar writes (or, with an empty value, removes) a per-user variable and broadcasts the change.
func setUserEnvVar(name, value string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if value == "" {
		if err := k.DeleteValue(name); err != nil && err != registry.ErrNotExist {
			return err
		}
	} else if err := k.SetStringValue(name, value); err != nil {
		return err
	}
	const hwndBroadcast, wmSettingChange, smtoAbortIfHung = 0xffff, 0x001A, 0x0002
	env, _ := syscall.UTF16PtrFromString("Environment")
	var res uintptr
	_, _, _ = windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW").Call(
		hwndBroadcast, wmSettingChange, 0, uintptr(unsafe.Pointer(env)), smtoAbortIfHung, 2000, uintptr(unsafe.Pointer(&res)))
	return nil
}

func hiddenCmd(name string, args ...string) *exec.Cmd {
	c := exec.Command(name, args...)
	c.SysProcAttr = hiddenProcAttr()
	return c
}

// sysRAM returns installed memory in bytes (0 when unknown).
func sysRAM() uint64 {
	var m struct {
		Length               uint32
		MemoryLoad           uint32
		TotalPhys            uint64
		AvailPhys            uint64
		TotalPageFile        uint64
		AvailPageFile        uint64
		TotalVirtual         uint64
		AvailVirtual         uint64
		AvailExtendedVirtual uint64
	}
	m.Length = uint32(unsafe.Sizeof(m))
	r, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx").Call(uintptr(unsafe.Pointer(&m)))
	if r == 0 {
		return 0
	}
	return m.TotalPhys
}

var (
	vramOnce sync.Once
	vramVal  uint64
)

// sysVRAM returns the memory of the largest NVIDIA graphics card in bytes, 0 when unknown.
func sysVRAM() uint64 {
	vramOnce.Do(func() {
		out, err := hiddenCmd("nvidia-smi", "--query-gpu=memory.total", "--format=csv,noheader,nounits").Output()
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(out), "\n") {
			if mb, err := strconv.ParseUint(strings.TrimSpace(line), 10, 64); err == nil && mb<<20 > vramVal {
				vramVal = mb << 20
			}
		}
	})
	return vramVal
}

func freeBytes(path string) (uint64, bool) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, false
	}
	var free, total, totalFree uint64
	if windows.GetDiskFreeSpaceEx(p, &free, &total, &totalFree) != nil {
		return 0, false
	}
	return free, true
}

// sysDrives lists the fixed disks (no USB sticks, network or optical drives).
func sysDrives() []driveInfo {
	out := []driveInfo{}
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return out
	}
	system := strings.ToUpper(defaultModelsDir()[:1])
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		letter := string(rune('A' + i))
		root := letter + `:\`
		p, _ := syscall.UTF16PtrFromString(root)
		if windows.GetDriveType(p) != windows.DRIVE_FIXED {
			continue
		}
		var free, total, totalFree uint64
		if windows.GetDiskFreeSpaceEx(p, &free, &total, &totalFree) != nil || total == 0 {
			continue
		}
		out = append(out, driveInfo{Root: root, Free: free, Total: total, System: letter == system, Path: modelsDirOnDrive(root)})
	}
	return out
}

// verifyOllamaInstaller requires a valid Authenticode signature from Ollama Inc.
func verifyOllamaInstaller(path string) error {
	script := "$s = Get-AuthenticodeSignature -LiteralPath '" + strings.ReplaceAll(path, "'", "''") + "'; " +
		"Write-Output $s.Status; Write-Output $s.SignerCertificate.Subject"
	out, err := hiddenCmd("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script).Output()
	if err != nil {
		return errors.New("the signature could not be checked")
	}
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(string(out)), "\r", ""), "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "Valid" {
		return errors.New("its signature is not valid")
	}
	if !strings.Contains(lines[1], "O=Ollama Inc.") {
		return errors.New("it is not signed by Ollama Inc.")
	}
	return nil
}

// runInstallerSilent runs the Ollama installer silently, per-user.
func runInstallerSilent(path string) error {
	cmd := hiddenCmd(path, "/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART", "/SP-")
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Minute):
		_ = cmd.Process.Kill()
		return errors.New("it did not finish in 20 minutes")
	}
}

// stopOllama stops the Ollama tray app and server.
func stopOllama() {
	_ = hiddenCmd("taskkill", "/f", "/im", "ollama app.exe").Run()
	_ = hiddenCmd("taskkill", "/f", "/im", "ollama.exe").Run()
	time.Sleep(1200 * time.Millisecond)
}

// pickFolderDialog shows a topmost folder picker and returns the chosen path ("" when cancelled).
func pickFolderDialog() (string, error) {
	const script = `
Add-Type -AssemblyName System.Windows.Forms
Add-Type -ReferencedAssemblies System.Windows.Forms -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
namespace Plypad {
  // The Explorer-style dialog (the one "Open file" uses) in pick-a-folder mode.
  [ComImport, Guid("DC1C5A9C-E88A-4DDE-A5A1-60F82A20AEF7")] class FileOpenDialogCom {}
  [ComImport, Guid("43826D1E-E718-42EE-BC55-A1E261C37BFE"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IShellItem {
    void BindToHandler(); void GetParent();
    void GetDisplayName(uint sigdn, [MarshalAs(UnmanagedType.LPWStr)] out string name);
    void GetAttributes(); void Compare();
  }
  [ComImport, Guid("42F85136-DB7E-439C-85F1-E4075D135FC8"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IFileDialog {
    [PreserveSig] int Show(IntPtr owner);
    void SetFileTypes(); void SetFileTypeIndex(); void GetFileTypeIndex(); void Advise(); void Unadvise();
    void SetOptions(uint fos); void GetOptions(out uint fos);
    void SetDefaultFolder(); void SetFolder(); void GetFolder(); void GetCurrentSelection(); void SetFileName(); void GetFileName();
    void SetTitle([MarshalAs(UnmanagedType.LPWStr)] string title);
    void SetOkButtonLabel([MarshalAs(UnmanagedType.LPWStr)] string text);
    void SetFileNameLabel();
    void GetResult(out IShellItem item);
  }
  public static class Win {
    [DllImport("user32.dll")] public static extern bool SetWindowPos(IntPtr h, IntPtr after, int x, int y, int cx, int cy, uint flags);
    [DllImport("user32.dll")] public static extern bool SetForegroundWindow(IntPtr h);
    [DllImport("user32.dll")] public static extern IntPtr GetLastActivePopup(IntPtr h);
    public static string PickFolder(IntPtr owner, string title) {
      var dlg = (IFileDialog)new FileOpenDialogCom();
      uint fos; dlg.GetOptions(out fos);
      dlg.SetOptions(fos | 0x20 | 0x40);            // FOS_PICKFOLDERS | FOS_FORCEFILESYSTEM
      dlg.SetTitle(title); dlg.SetOkButtonLabel("Select folder");
      if (dlg.Show(owner) != 0) return "";          // cancelled
      IShellItem item; dlg.GetResult(out item);
      string path; item.GetDisplayName(0x80058000, out path);   // SIGDN_FILESYSPATH
      return path;
    }
  }
}
'@
$owner = New-Object System.Windows.Forms.Form -Property @{ TopMost = $true; ShowInTaskbar = $false; Opacity = 0; Width = 1; Height = 1; StartPosition = 'CenterScreen' }
$owner.Show()
$timer = New-Object System.Windows.Forms.Timer -Property @{ Interval = 150 }
$script:ticks = 0
$timer.add_Tick({
    $popup = [Plypad.Win]::GetLastActivePopup($owner.Handle)
    if ($popup -ne $owner.Handle) {
        [void][Plypad.Win]::SetWindowPos($popup, [IntPtr](-1), 0, 0, 0, 0, 0x43)   # HWND_TOPMOST, keep size and place
        [void][Plypad.Win]::SetForegroundWindow($popup)
    }
    $script:ticks++
    if ($script:ticks -gt 20) { $timer.Stop() }
})
$timer.Start()
$path = [Plypad.Win]::PickFolder($owner.Handle, 'Choose a folder the chat model may read')
$timer.Stop(); $owner.Close()
if ($path) { [Console]::OutputEncoding = [Text.Encoding]::UTF8; Write-Output $path }
`
	// -EncodedCommand expects UTF-16LE, base64-encoded.
	u16 := utf16.Encode([]rune(script))
	raw := make([]byte, len(u16)*2)
	for i, c := range u16 {
		raw[i*2], raw[i*2+1] = byte(c), byte(c>>8)
	}
	cmd := exec.Command("powershell.exe", "-NoProfile", "-STA", "-ExecutionPolicy", "Bypass", "-EncodedCommand", base64.StdEncoding.EncodeToString(raw))
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// finalPath returns the resolved path of an open file or folder.
func finalPath(f *os.File) (string, error) {
	buf := make([]uint16, 1024)
	for {
		n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
		if n < uint32(len(buf)) {
			// Strip the \\?\ and \\?\UNC\ prefixes.
			p := windows.UTF16ToString(buf[:n])
			if rest, ok := strings.CutPrefix(p, `\\?\UNC\`); ok {
				return `\\` + rest, nil
			}
			return strings.TrimPrefix(p, `\\?\`), nil
		}
		buf = make([]uint16, n+1)
	}
}

// protectSecret / revealSecret encrypt and decrypt an API key with DPAPI for the current user.
func protectSecret(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	b := []byte(plain)
	in := windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
	var out windows.DataBlob
	if err := windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return "", err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return "dpapi:" + base64.StdEncoding.EncodeToString(unsafe.Slice(out.Data, out.Size)), nil
}

func revealSecret(stored string) (string, error) {
	if stored == "" {
		return "", nil
	}
	enc, ok := strings.CutPrefix(stored, "dpapi:")
	if !ok {
		return "", errors.New("unknown key format")
	}
	b, err := base64.StdEncoding.DecodeString(enc)
	if err != nil || len(b) == 0 {
		return "", errors.New("damaged key")
	}
	in := windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return "", err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return string(unsafe.Slice(out.Data, out.Size)), nil
}
