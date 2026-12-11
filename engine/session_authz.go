// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

// Session authorization: who may close a session and who may attach connections to it.

import (
	"encoding/json"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// shareVisitorEmail is the sender address of anonymous share-link visitors.
const shareVisitorEmail = "visitor@sharelink"

const shadowUsersMaxBytes = 1 << 20

func sessionGuardMode() string {
	v, ok := os.LookupEnv("PLYPOD_SCOPE_GUARD")
	if !ok {
		return "dry"
	}
	switch strings.ToLower(v) {
	case "off":
		return "off"
	case "dry":
		return "dry"
	}
	return "on"
}

func sessionCloseGuardOn() bool {
	return strings.ToLower(strings.TrimSpace(os.Getenv("PLYPOD_SESSION_CLOSE_GUARD"))) != "off"
}

func sessionBindOn() bool {
	return strings.ToLower(strings.TrimSpace(os.Getenv("PLYPOD_SESSION_BIND"))) != "off"
}

// isShareVisitor reports whether sender is an anonymous share-link visitor.
func isShareVisitor(sender string) bool {
	return strings.EqualFold(strings.TrimSpace(sender), shareVisitorEmail)
}

// sameRealSender reports whether a and b are the same user email.
func sameRealSender(a, b string) bool {
	return a == b && strings.Contains(a, "@") && !isShareVisitor(a)
}

// decodeSessionQueryID unescapes an ?id= query value, returning it unchanged on error.
func decodeSessionQueryID(raw string) string {
	if v, err := url.QueryUnescape(raw); err == nil {
		return v
	}
	return raw
}

// shadowUsersPaths returns the candidate locations of shadow_users.json.
func shadowUsersPaths() []string {
	if p := os.Getenv("PLYPOD_SHADOW_USERS"); p != "" {
		return []string{p}
	}
	var out []string
	if exe, err := os.Executable(); err == nil {
		d := filepath.Dir(exe)
		out = append(out, filepath.Join(d, "agent", "shadow_users.json"),
			filepath.Join(filepath.Dir(d), "agent", "shadow_users.json"))
	}
	return out
}

// shadowOwners returns the owner emails listed in shadow_users.json.
func shadowOwners() map[string]bool {
	out := map[string]bool{}
	for _, p := range shadowUsersPaths() {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		var data struct {
			Users []struct {
				Email  string      `json:"email"`
				Role   interface{} `json:"role"`
				Scopes interface{} `json:"scopes"`
			} `json:"users"`
		}
		err = json.NewDecoder(io.LimitReader(f, shadowUsersMaxBytes)).Decode(&data)
		f.Close()
		if err != nil {
			return out
		}
		for _, u := range data.Users {
			if r, _ := shadowRoleOf(u.Role, u.Scopes); r == "owner" && u.Email != "" {
				out[u.Email] = true
			}
		}
		return out
	}
	return out
}

// shadowRoleOf returns the role of a single shadow_users.json entry.
func shadowRoleOf(role, scopes interface{}) (string, bool) {
	if r, ok := role.(string); ok && strings.TrimSpace(r) != "" {
		r = strings.ToLower(strings.TrimSpace(r))
		if r == "owner" || r == "admin" {
			return r, true
		}
		return "", true
	}
	if sc, ok := scopes.([]interface{}); ok {
		for _, s := range sc {
			if s == "admin" {
				return "owner", true
			}
		}
	}
	return "", true
}

// shadowRole returns the role of email from shadow_users.json; known is false if the file is unavailable.
func shadowRole(email string) (role string, known bool) {
	for _, p := range shadowUsersPaths() {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		var data struct {
			Users []struct {
				Email  string      `json:"email"`
				Role   interface{} `json:"role"`
				Scopes interface{} `json:"scopes"`
			} `json:"users"`
		}
		err = json.NewDecoder(io.LimitReader(f, shadowUsersMaxBytes)).Decode(&data)
		f.Close()
		if err != nil {
			return "", false
		}
		if email == "" {
			return "", true
		}
		for _, u := range data.Users {
			if u.Email != email {
				continue
			}
			if r, ok := u.Role.(string); ok && strings.TrimSpace(r) != "" {
				r = strings.ToLower(strings.TrimSpace(r))
				if r == "owner" || r == "admin" {
					return r, true
				}
				return "", true
			}
			if sc, ok := u.Scopes.([]interface{}); ok {
				for _, s := range sc {
					if s == "admin" {
						return "owner", true
					}
				}
			}
			return "", true
		}
		return "", true
	}
	return "", false
}

// closeAllowed reports whether requester may close the session of target.
func closeAllowed(id, requester, target string, exists bool, role string, known bool, mode string, targetIsOwner bool) bool {
	if !exists || sameRealSender(requester, target) {
		return true
	}
	if role == "owner" {
		return true
	}
	if role == "admin" && !targetIsOwner {
		return true
	}
	if role == "admin" {
		if mode == "on" {
			log.Printf("[Roles] close of the owner's session %q by admin %q refused", id, logWho(requester))
			return false
		}
		log.Printf("[Roles] close of the owner's session %q by admin %q would be refused (mode=dry)", id, logWho(requester))
		return true
	}
	if mode == "on" {
		log.Printf("[Roles] close of session %q by %q refused: not the owner or an admin (known=%v)", id, logWho(requester), known)
		return false
	}
	if known {
		log.Printf("[Roles] close of session %q by %q would be refused (mode=dry)", id, logWho(requester))
	}
	return true
}

func closeGuardActive() (string, bool) {
	mode := sessionGuardMode()
	return mode, mode != "off" && sessionCloseGuardOn()
}

// MayCloseSession reports whether requester may close session id.
func (h *WebRTCHandler) MayCloseSession(id, requester string) bool {
	if sessionBindOn() && isShareVisitor(requester) {
		log.Printf("[Roles] close of session %q by a share-link visitor refused", id)
		return false
	}
	mode, active := closeGuardActive()
	if !active {
		return true
	}
	role, known := shadowRole(requester)
	owners := shadowOwners()
	h.mu.Lock()
	s, ok := h.sessions[id]
	target := ""
	if ok && s != nil && s.proxy != nil {
		target = s.proxy.senderEmail
	}
	h.mu.Unlock()
	return closeAllowed(id, requester, target, ok, role, known, mode, owners[target])
}

// CloseSessionAs closes session id on behalf of requester if allowed.
func (h *WebRTCHandler) CloseSessionAs(id, requester string) (allowed, closed bool) {
	if sessionBindOn() && isShareVisitor(requester) {
		log.Printf("[Roles] close of session %q by a share-link visitor refused", id)
		return false, false
	}
	mode, active := closeGuardActive()
	if !active {
		return true, h.CloseSession(id)
	}
	role, known := shadowRole(requester)
	owners := shadowOwners()
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.sessions[id]
	target := ""
	if ok && s != nil && s.proxy != nil {
		target = s.proxy.senderEmail
	}
	if !closeAllowed(id, requester, target, ok, role, known, mode, owners[target]) {
		return false, false
	}
	if !ok {
		return true, false
	}
	if s.pc != nil {
		go s.pc.Close()
	}
	s.closeAux()
	if s.proxy != nil {
		s.proxy.CancelAll()
	}
	delete(h.sessions, id)
	log.Printf("[WebRTC] Session %q force-closed", id)
	return true, true
}

const (
	sessionKeyOwnerTTL = time.Hour
	sessionKeyOwnerMax = 4096
)

type sessionKeyHolder struct {
	email string
	rank  int
	at    time.Time
}

var sessionKeyOwners = struct {
	sync.Mutex
	m map[string]sessionKeyHolder
}{m: map[string]sessionKeyHolder{}}

// sessionSenderRank returns the role rank of a sender.
func sessionSenderRank(email string) int {
	if !sessionBindOn() || !strings.Contains(email, "@") || isShareVisitor(email) {
		return 0
	}
	switch r, _ := shadowRole(email); r {
	case "owner":
		return 3
	case "admin":
		return 2
	}
	return 0
}

// rememberSessionKey records the sender holding a session key.
func rememberSessionKey(key, email string, rank int) {
	if !strings.Contains(email, "@") || isShareVisitor(email) {
		return
	}
	now := time.Now()
	sessionKeyOwners.Lock()
	defer sessionKeyOwners.Unlock()
	sessionKeyOwners.m[key] = sessionKeyHolder{email: email, rank: rank, at: now}
	if len(sessionKeyOwners.m) <= sessionKeyOwnerMax {
		return
	}
	oldestK, oldestT := "", now
	for k, v := range sessionKeyOwners.m {
		if now.Sub(v.at) > sessionKeyOwnerTTL {
			delete(sessionKeyOwners.m, k)
			continue
		}
		if v.at.Before(oldestT) {
			oldestK, oldestT = k, v.at
		}
	}
	if len(sessionKeyOwners.m) > sessionKeyOwnerMax && oldestK != "" {
		delete(sessionKeyOwners.m, oldestK)
	}
}

// sessionKeyRefusal returns a refusal reason for an offer on key, or "" if it is accepted.
func sessionKeyRefusal(key string, old *Session, sender string, rank int) string {
	if !sessionBindOn() {
		return ""
	}
	sessionKeyOwners.Lock()
	rec, hasRec := sessionKeyOwners.m[key]
	sessionKeyOwners.Unlock()
	if hasRec && time.Since(rec.at) > sessionKeyOwnerTTL {
		hasRec = false
	}
	holder, holderRank := "", 0
	switch {
	case old != nil && old.proxy != nil:
		holder = old.proxy.senderEmail
		if hasRec && rec.email == holder {
			holderRank = rec.rank
		}
	case old != nil:
		return ""
	case hasRec:
		holder, holderRank = rec.email, rec.rank
	default:
		return ""
	}
	if sameRealSender(sender, holder) {
		return ""
	}
	if rank > holderRank {
		log.Printf("[Roles] session key %q taken over by a higher role (%d > %d)", key, rank, holderRank)
		return ""
	}
	if old != nil {
		return "the session belongs to another sender"
	}
	return "the key was used by another sender in the last hour"
}

// touchLiveSessionKeys refreshes the timestamps of keys held by live sessions.
func touchLiveSessionKeys(live map[string]*Session) {
	if !sessionBindOn() || len(live) == 0 {
		return
	}
	now := time.Now()
	sessionKeyOwners.Lock()
	defer sessionKeyOwners.Unlock()
	for k := range live {
		if rec, ok := sessionKeyOwners.m[k]; ok {
			rec.at = now
			sessionKeyOwners.m[k] = rec
		}
	}
}

// resetSessionKeyOwners clears all key holders (tests only).
func resetSessionKeyOwners() {
	sessionKeyOwners.Lock()
	sessionKeyOwners.m = map[string]sessionKeyHolder{}
	sessionKeyOwners.Unlock()
}

// senderWithoutEmail returns the identity used for a sender without an email.
func senderWithoutEmail(display string) string {
	if !sessionBindOn() {
		return display
	}
	return "unknown"
}

// busyListFor returns the sessions from list that are visible to requester.
func busyListFor(list []SessionInfo, requester string) []SessionInfo {
	if sessionGuardMode() != "on" || !sessionCloseGuardOn() {
		return list
	}
	role, _ := shadowRole(requester)
	if role == "owner" {
		return list
	}
	var owners map[string]bool
	if role == "admin" {
		owners = shadowOwners()
	}
	out := make([]SessionInfo, 0, len(list))
	for _, s := range list {
		if sameRealSender(requester, s.Email) || (role == "admin" && !owners[s.Email]) {
			out = append(out, s)
		}
	}
	return out
}

// sessionIDOfProxy returns the id of the session that uses p, or "" if none.
func (h *WebRTCHandler) sessionIDOfProxy(p *Proxy) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, s := range h.sessions {
		if s != nil && s.proxy == p {
			return id
		}
	}
	return ""
}

// auxSenderAllowed reports whether sender may attach an extra connection to sess.
func auxSenderAllowed(sess *Session, sender string) bool {
	if !sessionBindOn() {
		return true
	}
	return sess != nil && sess.proxy != nil && sameRealSender(sender, sess.proxy.senderEmail)
}
