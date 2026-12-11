// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

// Package main is the Plypad Files launcher: local folder server, tunnel agent and device registration.
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const vpsURL = "https://plypad.com"

// Default port and local URL; main() replaces them with the actual bound port.
var (
	listen   = "8777"
	localURL = "http://127.0.0.1:8777"
)

func appDir() string {
	if d := os.Getenv("PLYPAD_APPDIR"); d != "" {
		return d // test override
	}
	if la := os.Getenv("LOCALAPPDATA"); la != "" {
		return filepath.Join(la, "plypad-files")
	}
	base, err := os.UserConfigDir()
	if err != nil || base == "" {
		base, _ = os.UserHomeDir()
	}
	return filepath.Join(base, "plypad-files")
}

func readTrim(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ensureIdentity creates the device id and key on first run and returns them.
func ensureIdentity(dir string) (string, string) {
	os.MkdirAll(dir, 0o755)
	idFile := filepath.Join(dir, "device.id")
	keyFile := filepath.Join(dir, "device.key")
	id := readTrim(idFile)
	if !strings.HasPrefix(id, "pc-") {
		id = "pc-" + strings.ToUpper(randHex(6)) // 12 hex chars
		os.WriteFile(idFile, []byte(id), 0o600)
	}
	key := readTrim(keyFile)
	if key == "" {
		key = randHex(32) // 64 hex chars
		os.WriteFile(keyFile, []byte(key), 0o600)
	}
	return id, key
}

// register registers the device with plypad.com. Errors are non-fatal.
func register(id, key string) error {
	body, _ := json.Marshal(map[string]string{"device_id": id, "device_secret": key})
	req, _ := http.NewRequest("POST", vpsURL+"/api/desktop/register", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("register HTTP %d", resp.StatusCode)
	}
	return nil
}

func logLine(dir, msg string) {
	f, err := os.OpenFile(filepath.Join(dir, "launcher.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		fmt.Fprintln(f, msg)
		f.Close()
	}
}

func saveFolder(dir, folder string) {
	os.MkdirAll(folder, 0o755)
	os.WriteFile(filepath.Join(dir, "folder.txt"), []byte(folder), 0o644)
}

func portFile(dir string) string { return filepath.Join(dir, "port.txt") }

func writePortFile(dir, port string) {
	os.WriteFile(portFile(dir), []byte(port), 0o644)
}

// readPortFileWait returns the port from port.txt, waiting briefly; falls back to the default port.
func readPortFileWait(dir string, wait time.Duration) string {
	deadline := time.Now().Add(wait)
	for {
		if p := readTrim(portFile(dir)); p != "" {
			return p
		}
		if time.Now().After(deadline) {
			return listen
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// main runs in one of four modes: run (default), --provision --dir <folder>, --open, --claim.
func main() {
	dir := appDir()
	args := os.Args[1:]
	mode, folderArg := "run", ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--provision":
			mode = "provision"
		case "--open":
			mode = "open"
		case "--claim":
			mode = "claim"
		case "--dir":
			if i+1 < len(args) {
				folderArg = args[i+1]
				i++
			}
		}
	}

	switch mode {
	case "open":
		port := readPortFileWait(dir, 3*time.Second)
		port = ensureRunning(dir, port) // start the app if it is not running
		openBrowser("http://127.0.0.1:" + port)
		return
	case "claim":
		id, _ := ensureIdentity(dir)
		openBrowser(vpsURL + "/desktop/claim?id=" + id)
		return
	case "provision":
		id, key := ensureIdentity(dir)
		folder := folderArg
		if folder == "" {
			folder = defaultFolder()
		}
		saveFolder(dir, folder)
		applyFolderIcon(dir, folder) // give the shared folder the Plypad icon in Explorer
		// Register now; the user links the device later with a pairing code. Non-fatal.
		if err := register(id, key); err != nil {
			logLine(dir, "register failed (will retry on run): "+err.Error())
		} else {
			logLine(dir, "registered "+id)
		}
		return // exit 0 either way so the installer proceeds
	}

	// run: provision-if-needed, serve, supervise agent, block forever.
	if alreadyRunning() {
		return
	}
	id, key := ensureIdentity(dir)
	folder := readTrim(filepath.Join(dir, "folder.txt"))
	if folder == "" {
		folder = defaultFolder()
		saveFolder(dir, folder)
	}
	applyFolderIcon(dir, folder)
	go func() { _ = register(id, key) }() // idempotent: ensure the device is registered
	port := os.Getenv("PLYPAD_FILES_PORT")
	if port == "" {
		port = listen
	}
	// Bind first: the server and the agent both use the actual bound port.
	ln, err := bindPreferring(port)
	if err != nil {
		logLine(dir, "listen failed: "+err.Error())
		return
	}
	listen = portOf(ln.Addr())
	localURL = "http://127.0.0.1:" + listen
	writePortFile(dir, listen)
	if listen != port {
		logLine(dir, "port "+port+" busy, serving on "+listen)
	}
	Configure(dir, vpsURL) // config dir for device credentials, base URL for plypad.com
	// restore the on/off state last chosen from the tray
	if _, err := os.Stat(filepath.Join(dir, "paused")); err == nil {
		agentCtl.paused = true
	}
	go func() {
		if err := ServeOn(ln, folder, listen); err != nil {
			logLine(dir, "server exited: "+err.Error())
		}
	}()
	go superviseAgent(dir, id)
	runApp(dir) // tray icon where available; blocks
}

// agentCtl tracks the tunnel agent process so the tray can turn it on and off.
var agentCtl struct {
	mu     sync.Mutex
	cmd    *exec.Cmd
	paused bool
}

func isPaused() bool {
	agentCtl.mu.Lock()
	defer agentCtl.mu.Unlock()
	return agentCtl.paused
}

func killAgent() {
	agentCtl.mu.Lock()
	c := agentCtl.cmd
	agentCtl.mu.Unlock()
	if c != nil && c.Process != nil {
		_ = c.Process.Kill()
	}
}

// pauseAgent stops (p=true) or resumes the tunnel agent; the choice is saved in <dir>/paused.
func pauseAgent(dir string, p bool) {
	agentCtl.mu.Lock()
	agentCtl.paused = p
	agentCtl.mu.Unlock()
	if p {
		killAgent()
		_ = os.WriteFile(filepath.Join(dir, "paused"), []byte("1"), 0o644)
	} else {
		_ = os.Remove(filepath.Join(dir, "paused"))
	}
}

// superviseAgent runs the tunnel agent without a console window and restarts it when it exits.
func superviseAgent(dir, id string) {
	agentPath := filepath.Join(filepath.Dir(exePath()), agentExe)
	// Agent output goes to agent.log, truncated on each launch.
	alog, _ := os.OpenFile(filepath.Join(dir, "agent.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	for {
		if isPaused() { // turned off from the tray
			time.Sleep(1 * time.Second)
			continue
		}
		cmd := exec.Command(agentPath)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"DEVICE_ID="+id,
			"PLYPOD_CONFIG_DIR="+dir,
			"VPS_URL="+vpsURL,
			"LOCAL_URL="+localURL,
			"PLYPOD_AGENT_QUIET=1",
		)
		if alog != nil {
			cmd.Stdout = alog
			cmd.Stderr = alog
		}
		cmd.SysProcAttr = hiddenProcAttr() // CREATE_NO_WINDOW on Windows
		agentCtl.mu.Lock()
		agentCtl.cmd = cmd
		agentCtl.mu.Unlock()
		if err := cmd.Run(); err != nil {
			logLine(dir, "agent exited: "+err.Error())
		}
		agentCtl.mu.Lock()
		agentCtl.cmd = nil
		agentCtl.mu.Unlock()
		time.Sleep(5 * time.Second)
	}
}

func exePath() string {
	if p, err := os.Executable(); err == nil {
		return p
	}
	return "."
}

// serverUp reports whether a folder server is already listening on the given port.
func serverUp(port string) bool {
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 500*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// ensureRunning starts run mode in the background if nothing serves on port and returns the live port.
func ensureRunning(dir, port string) string {
	if serverUp(port) {
		return port
	}
	cmd := exec.Command(exePath()) // no args: run mode
	cmd.SysProcAttr = hiddenProcAttr()
	if cmd.Start() != nil {
		return port
	}
	_ = cmd.Process.Release() // detach
	for i := 0; i < 40; i++ { // up to 10 s for the new instance to write port.txt
		time.Sleep(250 * time.Millisecond)
		if p := readTrim(portFile(dir)); p != "" && serverUp(p) {
			return p
		}
	}
	return port
}
