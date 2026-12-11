// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

// Config holds all runtime settings loaded from environment variables.
type Config struct {
	VPSURL       string // e.g. https://plypad.com
	DeviceID     string // UUID of the device registered on the server
	DeviceSecret string // secret for device authentication
	LocalURL     string // local file server
}

// AgentVersion is the version of this Go binary itself.
const AgentVersion = "1.0.0"

var agentQuiet bool

func logv(format string, args ...any) {
	if !agentQuiet {
		log.Printf(format, args...)
	}
}

func main() {
	log.SetFlags(log.Ltime | log.Lmicroseconds)
	agentQuiet = os.Getenv("PLYPOD_AGENT_QUIET") != ""

	// --version flag
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-v") {
		fmt.Printf("plypod_agent %s\n", AgentVersion)
		os.Exit(0)
	}

	// DEVICE_ID: env var > saved file.
	deviceID := os.Getenv("DEVICE_ID")
	if deviceID == "" {
		deviceID = readSavedDeviceID()
	}
	if deviceID == "" {
		log.Fatalf("[Main] DEVICE_ID is not set")
	}
	saveDeviceID(deviceID)

	// DEVICE_SECRET: env var > device.key in the config directory (created on first run).
	deviceSecret := os.Getenv("DEVICE_SECRET")
	if deviceSecret == "" {
		var err error
		deviceSecret, err = getOrCreateDeviceSecret()
		if err != nil {
			log.Fatalf("[Main] Cannot determine DEVICE_SECRET: %v", err)
		}
	}

	cfg := Config{
		VPSURL:       getEnv("VPS_URL", "https://plypad.com"),
		DeviceID:     deviceID,
		DeviceSecret: deviceSecret,
		LocalURL:     getEnv("LOCAL_URL", "http://127.0.0.1:8777"),
	}

	log.Printf("[Main] Plypod Go Agent starting")
	log.Printf("[Main] Server: %s", cfg.VPSURL)
	log.Printf("[Main] Device: %s", cfg.DeviceID)
	log.Printf("[Main] agent started")

	agent := NewAgent(cfg)

	// Graceful shutdown on Ctrl-C / SIGTERM
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		sig := <-sigCh
		log.Printf("[Main] Received %s, shutting down...", sig)
		os.Exit(0)
	}()

	agent.Run() // blocks forever
}

func getEnv(key, defaultVal string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultVal
}

var secretKeyPath = getCredentialPath("device.key")
var deviceIDPath = getCredentialPath("device.id")

// getCredentialPath returns the path of a file in the config directory:
// PLYPOD_CONFIG_DIR if set, otherwise the current directory.
func getCredentialPath(filename string) string {
	if dir := os.Getenv("PLYPOD_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, filename)
	}
	return filepath.Join(".", filename)
}

// readSavedDeviceID returns the previously saved device id, or "" if it is missing or invalid.
func readSavedDeviceID() string {
	data, err := os.ReadFile(deviceIDPath)
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(string(data))
	if strings.HasPrefix(id, "pc-") {
		return id
	}
	return ""
}

// saveDeviceID writes the device ID to a file, skipping the write when it is unchanged.
func saveDeviceID(deviceID string) {
	if data, err := os.ReadFile(deviceIDPath); err == nil && string(data) == deviceID+"\n" {
		return
	}
	dir := filepath.Dir(deviceIDPath)
	os.MkdirAll(dir, 0700)
	if err := writeFileDurable(deviceIDPath, []byte(deviceID+"\n"), 0644); err != nil {
		log.Printf("[Main] WARNING: cannot write %s: %v", deviceIDPath, err)
	}
}

// getOrCreateDeviceSecret reads the secret from device.key.
// If the file doesn't exist, generates a new 256-bit secret and saves it.
func getOrCreateDeviceSecret() (string, error) {
	// Try to read existing secret
	data, err := os.ReadFile(secretKeyPath)
	if err == nil {
		secret := strings.TrimSpace(string(data))
		if len(secret) >= 32 {
			return secret, nil
		}
	}

	// Generate new secret (64 hex chars = 256 bits)
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("failed to generate secret: %w", err)
	}
	secret := hex.EncodeToString(buf)

	// Ensure directory exists
	dir := filepath.Dir(secretKeyPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", fmt.Errorf("failed to create %s: %w", dir, err)
	}

	// Write secret file (owner read/write only)
	if err := os.WriteFile(secretKeyPath, []byte(secret+"\n"), 0600); err != nil {
		return "", fmt.Errorf("failed to write %s: %w", secretKeyPath, err)
	}

	log.Printf("[Main] Generated new DEVICE_SECRET, saved to %s", secretKeyPath)
	return secret, nil
}
