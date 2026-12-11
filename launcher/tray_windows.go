// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build windows

package main

import (
	_ "embed"

	"fyne.io/systray"
)

//go:embed tray.ico
var trayIcon []byte

// runApp shows the tray icon menu (On/Off, Open folder, Show in file manager, Chat, Quit) and blocks until Quit.
func runApp(dir string) {
	systray.Run(func() { onTrayReady(dir) }, func() {})
}

func onTrayReady(dir string) {
	systray.SetIcon(trayIcon)
	systray.SetTitle("Plypad Files")
	systray.SetTooltip("Plypad Files")

	mStatus := systray.AddMenuItem("Status: On", "")
	mStatus.Disable()
	mToggle := systray.AddMenuItem("Turn Off", "Stop sharing this folder")
	systray.AddSeparator()
	mOpen := systray.AddMenuItem("Open folder", "Open this folder in your browser")
	mReveal := systray.AddMenuItem("Show in file manager", "Open this folder in your file manager")
	mChat := systray.AddMenuItem("Chat", "Chat with an AI model that runs on this PC")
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

	// onReady must not block: handle clicks in a goroutine, let systray.Run drive
	// the native event loop.
	go func() {
		for {
			select {
			case <-mToggle.ClickedCh:
				pauseAgent(dir, !isPaused()) // Off kills the agent -> device offline
				refresh()
			case <-mOpen.ClickedCh:
				openBrowser(localURL)
			case <-mReveal.ClickedCh:
				openBrowser(root) // FileProtocolHandler on a folder path opens Explorer
			case <-mChat.ClickedCh:
				openBrowser(localURL + "/#chat") // the Chat tab of the same UI
			case <-mQuit.ClickedCh:
				killAgent()
				systray.Quit()
				return
			}
		}
	}()
}
