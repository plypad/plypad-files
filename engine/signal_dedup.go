// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	signalSeenTTL  = 2 * time.Hour
	signalSeenMax  = 2048
	signalSeenFile = "signal_seen.json"
)

// signalSeenStore remembers fingerprints of already processed signals.
type signalSeenStore struct {
	mu   sync.Mutex
	on   bool
	path string
	seen map[string]int64 // fingerprint -> unix time first seen
	kick chan struct{}
	now  func() time.Time
	warn bool // save failure already logged
}

var (
	signalSeenOnce sync.Once
	signalSeen     *signalSeenStore
)

// signalRepeat reports whether the signal was already seen and records new ones.
func signalRepeat(msg SignalMessage) bool {
	signalSeenOnce.Do(func() {
		off := strings.EqualFold(strings.TrimSpace(os.Getenv("PLYPOD_SIGNAL_DEDUP")), "off")
		signalSeen = newSignalSeenStore(getCredentialPath(signalSeenFile), !off, time.Now)
	})
	return signalSeen.repeat(msg)
}

// signalKey returns the signal fingerprint, or "" for untracked types.
func signalKey(msg SignalMessage) string {
	switch msg.Type {
	case "webrtc_offer", "offer", "webrtc_offer2", "webrtc_offer3", "webrtc_offer4", "webrtc_offer_up":
		var p struct {
			SDP string `json:"sdp"`
		}
		if json.Unmarshal(msg.Payload, &p) != nil || p.SDP == "" {
			return ""
		}
		sum := sha256.Sum256([]byte(p.SDP))
		return msg.Type + "|" + msg.ReqID + "|" + hex.EncodeToString(sum[:16])
	}
	return ""
}

func newSignalSeenStore(path string, on bool, now func() time.Time) *signalSeenStore {
	s := openSignalSeen(path, on, now)
	if !on {
		log.Printf("[Signal] repeat guard OFF (PLYPOD_SIGNAL_DEDUP=off)")
		return s
	}
	s.kick = make(chan struct{}, 1)
	go s.saveLoop()
	log.Printf("[Signal] repeat guard on, %d remembered", len(s.seen))
	return s
}

// openSignalSeen loads the store without starting the background saver.
func openSignalSeen(path string, on bool, now func() time.Time) *signalSeenStore {
	s := &signalSeenStore{on: on, path: path, seen: make(map[string]int64), now: now}
	if on {
		s.load()
	}
	return s
}

func (s *signalSeenStore) repeat(msg SignalMessage) bool {
	if s == nil || !s.on {
		return false
	}
	key := signalKey(msg)
	if key == "" {
		return false
	}
	now := s.now().Unix()
	ttl := int64(signalSeenTTL / time.Second)

	s.mu.Lock()
	if t, ok := s.seen[key]; ok && now-t < ttl {
		s.mu.Unlock()
		age := now - t
		if age < 0 {
			age = 0
		}
		log.Printf("[Signal] repeat ignored: %s (first seen %ds ago)", key, age)
		return true
	}
	s.seen[key] = now
	s.pruneLocked(now)
	s.mu.Unlock()

	if s.kick != nil {
		select {
		case s.kick <- struct{}{}:
		default:
		}
	}
	return false
}

// pruneLocked keeps the store within signalSeenMax entries. Caller holds s.mu.
func (s *signalSeenStore) pruneLocked(now int64) {
	if len(s.seen) <= signalSeenMax {
		return
	}
	ttl := int64(signalSeenTTL / time.Second)
	for k, t := range s.seen {
		if now-t >= ttl {
			delete(s.seen, k)
		}
	}
	if len(s.seen) <= signalSeenMax {
		return
	}
	type entry struct {
		key string
		t   int64
	}
	all := make([]entry, 0, len(s.seen))
	for k, t := range s.seen {
		all = append(all, entry{k, t})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].t < all[j].t })
	for _, e := range all[:len(all)-signalSeenMax*3/4] {
		delete(s.seen, e.key)
	}
}

func (s *signalSeenStore) load() {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var m map[string]int64
	if err := json.Unmarshal(data, &m); err != nil {
		log.Printf("[Signal] %s unreadable (%v), starting empty", s.path, err)
		return
	}
	now := s.now().Unix()
	ttl := int64(signalSeenTTL / time.Second)
	for k, t := range m {
		if k != "" && now-t < ttl {
			s.seen[k] = t
		}
	}
	s.pruneLocked(now)
}

// saveLoop writes the store to disk in the background.
func (s *signalSeenStore) saveLoop() {
	for range s.kick {
		s.save()
		time.Sleep(time.Second)
	}
}

func (s *signalSeenStore) save() {
	now := s.now().Unix()
	ttl := int64(signalSeenTTL / time.Second)
	s.mu.Lock()
	snap := make(map[string]int64, len(s.seen))
	for k, t := range s.seen {
		if now-t < ttl {
			snap[k] = t
		} else {
			delete(s.seen, k)
		}
	}
	s.mu.Unlock()

	data, err := json.Marshal(snap)
	if err != nil {
		return
	}
	tmp := s.path + ".tmp"
	if err = os.WriteFile(tmp, data, 0600); err == nil {
		err = os.Rename(tmp, s.path)
	}
	if err != nil {
		os.Remove(tmp)
		if !s.warn {
			s.warn = true
			log.Printf("[Signal] WARNING: cannot save %s: %v (repeat guard keeps working in memory)", s.path, err)
		}
	}
}
