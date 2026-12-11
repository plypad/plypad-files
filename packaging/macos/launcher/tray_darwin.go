// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

//go:build darwin

// Menu bar item for macOS. Replaces tray_other.go in the macOS build.
package main

import (
	_ "embed"
	"os"
	"os/signal"
	"syscall"

	"fyne.io/systray"
)

// trayTemplate is a template image: macOS uses only its alpha channel.
//
//go:embed trayTemplate.tiff
var trayTemplate []byte

// runApp shows the menu bar item and blocks until Quit. The app has no window or
// Dock icon, so a start by the user also opens the folder in the browser.
func runApp(dir string) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		<-sig
		killAgent()
		os.Exit(0)
	}()
	if !startedAtLogin() {
		openBrowser(localURL)
	}
	systray.Run(func() { onTrayReady(dir) }, func() {})
}

func onTrayReady(dir string) {
	systray.SetTemplateIcon(trayTemplate, trayTemplate)
	systray.SetTooltip("Plypad Files")
	watchReopen()

	mStatus := systray.AddMenuItem("Status: On", "")
	mStatus.Disable()
	mToggle := systray.AddMenuItem("Turn Off", "Stop sharing this folder")
	systray.AddSeparator()
	mOpen := systray.AddMenuItem("Open folder", "Open this folder in your browser")
	mReveal := systray.AddMenuItem("Show in Finder", "Show this folder in Finder")
	systray.AddSeparator()
	mLogin := systray.AddMenuItemCheckbox("Open at Login", "Start Plypad Files when you log in", loginItemEnabled())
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
		if loginItemEnabled() {
			mLogin.Check()
		} else {
			mLogin.Uncheck()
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
				openBrowser(root)
			case <-mLogin.ClickedCh:
				if err := setLoginItem(!loginItemEnabled()); err != nil {
					logLine(dir, "login item: "+err.Error())
				}
				refresh()
			case <-mQuit.ClickedCh:
				killAgent()
				systray.Quit()
				return
			}
		}
	}()
}
