// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build linux

package main

import (
	_ "embed"
	"os"
	"os/exec"

	"fyne.io/systray"
)

//go:embed tray.png
var trayIconPNG []byte

// quitRequested is set only by the Quit menu item.
var quitRequested bool

// runApp shows the tray icon (On/Off, Open folder, Quit) and blocks. Without a
// DBus session bus, or if the tray exits on its own, it keeps running headless.
func runApp(dir string) {
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		logLine(dir, "tray: no DBus session bus, running headless")
		select {} // server and agent run in their own goroutines
	}
	systray.Run(func() { onTrayReady(dir) }, func() {})

	// systray.Run can also return when no tray host is available.
	if !quitRequested {
		logLine(dir, "tray: exited on its own (no StatusNotifier host?) - continuing headless")
		select {}
	}
}

func onTrayReady(dir string) {
	systray.SetIcon(trayIconPNG)
	systray.SetTitle("Plypad Files")
	systray.SetTooltip("Plypad Files")

	mStatus := systray.AddMenuItem("Status: On", "")
	mStatus.Disable()
	mToggle := systray.AddMenuItem("Turn Off", "Stop sharing this folder")
	systray.AddSeparator()
	mOpen := systray.AddMenuItem("Open folder", "Open this folder in your browser")
	mReveal := systray.AddMenuItem("Show in file manager", "Open this folder in your file manager")
	mQuit := systray.AddMenuItem("Quit", "Stop Plypad Files")

	refresh := func() {
		if isPaused() {
			mStatus.SetTitle("Status: Off")
			mToggle.SetTitle("Turn On")
			systray.SetTooltip("Plypad Files - Off")
		} else {
			mStatus.SetTitle("Status: On")
			mToggle.SetTitle("Turn Off")
			systray.SetTooltip("Plypad Files - On")
		}
	}
	refresh()

	// onReady must not block: handle clicks in a goroutine.
	go func() {
		for {
			select {
			case <-mToggle.ClickedCh:
				pauseAgent(dir, !isPaused()) // Off stops the agent -> device offline
				refresh()
			case <-mOpen.ClickedCh:
				openBrowser(localURL)
			case <-mReveal.ClickedCh:
				openBrowser(root) // xdg-open on a folder path opens the file manager
			case <-mQuit.ClickedCh:
				quitRequested = true
				killAgent()
				// Stop the systemd user unit so it is not restarted; a no-op
				// when not running under systemd.
				_ = exec.Command("systemctl", "--user", "stop", "plypad-files.service").Run()
				systray.Quit()
				return
			}
		}
	}()
}
