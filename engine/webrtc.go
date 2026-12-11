// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

// WebRTC peer connection setup, session management and data channel handling.

import (
	"encoding/json"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/pion/webrtc/v3"
)

// buildICEServers returns the STUN servers.
func buildICEServers(cfg Config) []webrtc.ICEServer {
	return []webrtc.ICEServer{
		{
			URLs: []string{
				"stun:stun.l.google.com:19302",
				"stun:stun1.l.google.com:19302",
				"stun:turn.plypad.com:3478",
			},
		},
	}
}

// Session.

const maxSessions = 5

// idleSessionTimeout is how long a session may stay silent before it is removed.
const idleSessionTimeout = 5 * time.Minute

// Session represents a single WebRTC peer connection with its own proxy.
type Session struct {
	id                string // session key (req_id or email or "default")
	pc                *webrtc.PeerConnection
	proxy             *Proxy
	createdAt         time.Time
	lastActivity      time.Time // updated on every DC message; used for idle timeout
	offerGen          uint64    // detect superseded offers within this session
	pendingCandidates []webrtc.ICECandidateInit

	// Auxiliary upload peer connections (webrtc_pc2.go).
	aux [numAuxPC]auxConn

	// Background relay-to-direct upgrade peer connection (webrtc_upgrade.go).
	pcUp upgradeConn
}

// WebRTCHandler.

type WebRTCHandler struct {
	cfg   Config
	agent *Agent

	mu            sync.Mutex
	sessions      map[string]*Session
	lastSessionID string // for routing candidates without req_id
}

func NewWebRTCHandler(cfg Config, agent *Agent) *WebRTCHandler {
	h := &WebRTCHandler{
		cfg:      cfg,
		agent:    agent,
		sessions: make(map[string]*Session),
	}
	go h.cleanupLoop()
	return h
}

// cleanupLoop periodically removes closed, failed, disconnected and idle sessions.
func (h *WebRTCHandler) cleanupLoop() {
	for {
		time.Sleep(10 * time.Second)
		h.mu.Lock()
		now := time.Now()
		for id, s := range h.sessions {
			if s.pc == nil {
				log.Printf("[WebRTC] Cleanup: removing session %q (nil PC)", id)
				s.closeAux()
				s.proxy.CancelAll()
				delete(h.sessions, id)
				continue
			}
			state := s.pc.ConnectionState()
			// A connected session with active requests counts as active.
			if state == webrtc.PeerConnectionStateConnected &&
				s.proxy != nil && s.proxy.ActiveRequestCount() > 0 {
				s.lastActivity = now
			}
			idle := now.Sub(s.lastActivity)

			remove := false
			switch {
			case state == webrtc.PeerConnectionStateClosed ||
				state == webrtc.PeerConnectionStateFailed:
				remove = true
			case state == webrtc.PeerConnectionStateDisconnected && idle > 30*time.Second:
				remove = true
			case idle > idleSessionTimeout:
				remove = true
			}

			if remove {
				log.Printf("[WebRTC] Cleanup: removing session %q (state=%s, idle=%s)", id, state, idle.Round(time.Second))
				go s.pc.Close()
				s.closeAux()
				s.proxy.CancelAll()
				delete(h.sessions, id)
			}
		}
		touchLiveSessionKeys(h.sessions)
		h.mu.Unlock()
	}
}

// SessionInfo describes an active connection for the UI.
type SessionInfo struct {
	ID        string `json:"id"`
	Email     string `json:"email"`
	Name      string `json:"name"`
	ConnType  string `json:"conn_type"`
	CreatedAt string `json:"created_at"`
	Uptime    int64  `json:"uptime_seconds"`
	State     string `json:"state"`
}

// ListSessions returns info about all active WebRTC sessions.
func (h *WebRTCHandler) ListSessions() []SessionInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]SessionInfo, 0, len(h.sessions))
	for _, s := range h.sessions {
		if s == nil || s.pc == nil {
			continue
		}
		state := s.pc.ConnectionState().String()
		out = append(out, SessionInfo{
			ID:        s.id,
			Email:     s.proxy.senderEmail,
			Name:      s.proxy.senderName,
			ConnType:  s.proxy.connType,
			CreatedAt: s.createdAt.UTC().Format(time.RFC3339),
			Uptime:    int64(time.Since(s.createdAt).Seconds()),
			State:     state,
		})
	}
	return out
}

// CloseSession forcibly closes a session by its ID.
func (h *WebRTCHandler) CloseSession(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.sessions[id]
	if !ok {
		return false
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
	return true
}

// sessionKey determines the session key for an offer.
// Priority: reqID > senderEmail > "default"
func sessionKey(reqID, senderEmail string) string {
	if reqID != "" {
		return reqID
	}
	if senderEmail != "" {
		return senderEmail
	}
	return "default"
}

// AddCandidate adds a remote ICE candidate to the appropriate session.
// If reqID is provided, route to that session. Otherwise use lastSessionID.
func (h *WebRTCHandler) AddCandidate(reqID, candidate, sdpMid string, sdpMLineIndex uint16) {
	init := webrtc.ICECandidateInit{
		Candidate:     candidate,
		SDPMid:        &sdpMid,
		SDPMLineIndex: &sdpMLineIndex,
	}

	h.mu.Lock()
	var session *Session
	if reqID != "" {
		session = h.sessions[reqID]
	}
	if session == nil && h.lastSessionID != "" {
		session = h.sessions[h.lastSessionID]
	}
	if session == nil {
		for _, s := range h.sessions {
			session = s
			break
		}
	}
	if session == nil {
		h.mu.Unlock()
		log.Printf("[WebRTC] No session for candidate (reqID=%q), dropped", reqID)
		return
	}

	pc := session.pc
	if pc == nil {
		session.pendingCandidates = append(session.pendingCandidates, init)
		h.mu.Unlock()
		logv("[WebRTC] Buffered candidate for session %q: %s", session.id, truncate(candidate, 60))
		return
	}
	h.mu.Unlock()

	if err := pc.AddICECandidate(init); err != nil {
		log.Printf("[WebRTC] AddICECandidate error: %v", err)
	} else {
		logv("[WebRTC] Added remote candidate: %s", truncate(candidate, 60))
	}
}

// HandleOffer creates a PeerConnection for the given session key.
// Only the session with the same key is replaced; other sessions are untouched.
func (h *WebRTCHandler) HandleOffer(offerSDP, reqID, answerType, senderEmail, senderName string) {
	key := sessionKey(reqID, senderEmail)
	log.Printf("[WebRTC] Handling offer (session=%q req_id=%q sender=%q)", key, reqID, logWho(senderEmail))
	rank := sessionSenderRank(senderEmail)

	h.mu.Lock()

	if why := sessionKeyRefusal(key, h.sessions[key], senderEmail, rank); why != "" {
		h.mu.Unlock()
		log.Printf("[WebRTC] Offer for session %q from another sender %q: refused (%s)", key, logWho(senderEmail), why)
		return
	}

	// Replace the session with the same key.
	if old, exists := h.sessions[key]; exists {
		if old.pc != nil {
			go old.pc.Close()
		}
		old.closeAux()
		old.proxy.CancelAll()
		delete(h.sessions, key)
		log.Printf("[WebRTC] Closed previous session %q", key)
	}

	// Remove failed and closed sessions, plus disconnected sessions of the same sender.
	for id, s := range h.sessions {
		if s == nil || s.pc == nil {
			continue
		}
		sameUser := senderEmail != "" && s.proxy != nil && s.proxy.senderEmail == senderEmail
		state := s.pc.ConnectionState()
		dead := state == webrtc.PeerConnectionStateFailed ||
			state == webrtc.PeerConnectionStateClosed ||
			(sameUser && state == webrtc.PeerConnectionStateDisconnected)
		if !dead {
			continue
		}
		log.Printf("[WebRTC] Cleaning stale session %q (state=%s, same_user=%v)", id, state, sameUser)
		go s.pc.Close()
		s.closeAux()
		if s.proxy != nil {
			s.proxy.CancelAll()
		}
		delete(h.sessions, id)
	}

	// When all slots are taken, refuse the offer and report the busy sessions.
	if len(h.sessions) >= maxSessions {
		busy := make([]SessionInfo, 0, len(h.sessions))
		for _, s := range h.sessions {
			if s == nil || s.pc == nil || s.proxy == nil {
				continue
			}
			busy = append(busy, SessionInfo{
				ID:        s.id,
				Email:     s.proxy.senderEmail,
				Name:      s.proxy.senderName,
				ConnType:  s.proxy.connType,
				CreatedAt: s.createdAt.UTC().Format(time.RFC3339),
				Uptime:    int64(time.Since(s.createdAt).Seconds()),
				State:     s.pc.ConnectionState().String(),
			})
		}
		used := len(h.sessions)
		h.mu.Unlock()
		busy = busyListFor(busy, senderEmail)

		log.Printf("[WebRTC] Device busy %d/%d — refusing offer (req_id=%q sender=%q)",
			used, maxSessions, reqID, logWho(senderEmail))
		if err := h.agent.SendAnswerPayload(map[string]interface{}{
			"type":     "answer",
			"busy":     true,
			"used":     used,
			"max":      maxSessions,
			"sessions": busy,
		}, reqID, answerType); err != nil {
			log.Printf("[WebRTC] Busy answer send error: %v", err)
		}
		return
	}

	newProxy := NewProxy(h.cfg.LocalURL, h.cfg.DeviceID)
	newProxy.SetHandler(h)
	newProxy.SetSenderEmail(senderEmail)
	newProxy.SetSenderName(senderName)
	now := time.Now()
	sess := &Session{
		id:           key,
		proxy:        newProxy,
		createdAt:    now,
		lastActivity: now,
	}
	sess.offerGen++
	myGen := sess.offerGen
	h.sessions[key] = sess
	h.lastSessionID = key
	rememberSessionKey(key, senderEmail, rank)
	h.mu.Unlock()

	se := webrtc.SettingEngine{}
	se.SetNetworkTypes(iceNetworkTypes())
	// IPv4 plus global unicast IPv6 only.
	se.SetIPFilter(func(ip net.IP) bool {
		if ip.To4() != nil {
			return true
		}
		return ip.IsGlobalUnicast() && !ip.IsPrivate()
	})
	// Skip virtual bridge interfaces when gathering candidates.
	se.SetInterfaceFilter(func(name string) bool {
		for _, p := range []string{"docker", "br-", "veth", "virbr", "vmnet"} {
			if strings.HasPrefix(name, p) {
				return false
			}
		}
		return true
	})
	// Prefer direct candidate pairs over relay.
	se.SetRelayAcceptanceMinWait(8 * time.Second)
	se.SetSCTPMaxReceiveBufferSize(16 * 1024 * 1024)
	se.EnableSCTPZeroChecksum(true)
	api := webrtc.NewAPI(webrtc.WithSettingEngine(se))

	pc, err := api.NewPeerConnection(webrtc.Configuration{
		ICEServers:           buildICEServers(h.cfg),
		ICECandidatePoolSize: 15,
	})
	if err != nil {
		log.Printf("[WebRTC] NewPeerConnection error: %v", err)
		h.mu.Lock()
		delete(h.sessions, key)
		h.mu.Unlock()
		return
	}

	h.mu.Lock()
	sess.pc = pc
	h.mu.Unlock()

	sess.proxy.SetPC(pc)

	// State logging.
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		log.Printf("[WebRTC] [%s] ConnectionState → %s", key, s)
		switch s {
		case webrtc.PeerConnectionStateConnected:
			go func() {
				connType := logICEConnectionType(pc)
				sess.proxy.SetConnType(connType)
			}()
		case webrtc.PeerConnectionStateFailed:
			pc.Close()
		case webrtc.PeerConnectionStateDisconnected:
			// Leave the connection open so ICE can recover.
			log.Printf("[WebRTC] [%s] Disconnected — waiting for ICE recovery (not closing)", key)
		}
	})

	pc.OnICEConnectionStateChange(func(s webrtc.ICEConnectionState) {
		log.Printf("[WebRTC] ICEConnectionState → %s", s)
	})

	pc.OnICEGatheringStateChange(func(s webrtc.ICEGathererState) {
		log.Printf("[WebRTC] ICEGatheringState → %s", s)
	})

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			log.Printf("[WebRTC] Local ICE gathering complete (nil candidate)")
			return
		}
		logv("[WebRTC] Local candidate: %s %s %s:%d",
			c.Typ, c.Protocol, c.Address, c.Port)
	})

	// DataChannel handler.
	onBye := func() {
		h.mu.Lock()
		if s, ok := h.sessions[key]; ok && s != nil {
			if s.pc != nil {
				go s.pc.Close()
			}
			s.closeAux()
			s.proxy.CancelAll()
			delete(h.sessions, key)
			log.Printf("[WebRTC] Session %q closed gracefully (bye)", key)
		}
		h.mu.Unlock()
	}

	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		log.Printf("[WebRTC] DataChannel '%s' (id=%v) opened [session=%s]", dc.Label(), dc.ID(), key)
		if dc.Label() == "plypod_data" {
			setupDataOnlyChannel(dc, sess, onBye)
		} else {
			setupDataChannel(dc, sess, onBye)
		}
	})

	// Set remote description (the browser's offer).
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  offerSDP,
	}); err != nil {
		log.Printf("[WebRTC] SetRemoteDescription error: %v", err)
		pc.Close()
		h.mu.Lock()
		delete(h.sessions, key)
		h.mu.Unlock()
		return
	}

	// Create answer.
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		log.Printf("[WebRTC] CreateAnswer error: %v", err)
		pc.Close()
		h.mu.Lock()
		delete(h.sessions, key)
		h.mu.Unlock()
		return
	}

	gatherComplete := webrtc.GatheringCompletePromise(pc)

	if err := pc.SetLocalDescription(answer); err != nil {
		log.Printf("[WebRTC] SetLocalDescription error: %v", err)
		pc.Close()
		h.mu.Lock()
		delete(h.sessions, key)
		h.mu.Unlock()
		return
	}

	// Drain candidates buffered before SetLocalDescription.
	h.mu.Lock()
	pending := sess.pendingCandidates
	sess.pendingCandidates = nil
	h.mu.Unlock()

	for _, c := range pending {
		if err := pc.AddICECandidate(c); err != nil {
			log.Printf("[WebRTC] AddICECandidate (buffered) error: %v", err)
		} else {
			logv("[WebRTC] Applied buffered candidate: %s", truncate(c.Candidate, 60))
		}
	}

	// Wait for all ICE candidates to be gathered.
	log.Printf("[WebRTC] Waiting for ICE gathering (max 8s)...")
	select {
	case <-gatherComplete:
		log.Printf("[WebRTC] ICE gathering complete")
	case <-time.After(8 * time.Second):
		log.Printf("[WebRTC] ICE gathering timeout — sending partial answer")
	}

	// If a newer offer arrived for this same session, discard this answer.
	h.mu.Lock()
	superseded := false
	if s, ok := h.sessions[key]; ok {
		superseded = s.offerGen != myGen
	} else {
		superseded = true // session was removed
	}
	h.mu.Unlock()
	if superseded {
		log.Printf("[WebRTC] Offer superseded by newer connection, discarding stale answer (session=%q)", key)
		pc.Close()
		return
	}

	finalSDP := sanitizeSDPCandidates(pc.LocalDescription().SDP)

	if err := h.agent.SendAnswer(finalSDP, reqID, answerType); err != nil {
		log.Printf("[WebRTC] SendAnswer error: %v", err)
		pc.Close()
		return
	}

	log.Printf("[WebRTC] Answer sent for session %q, waiting for browser to connect...", key)
	log.Printf("[WebRTC] Active sessions: %d", len(h.sessions))
}

// DataChannel setup.

// setupDataOnlyChannel handles the dedicated "plypod_data" binary channel.
func setupDataOnlyChannel(dc *webrtc.DataChannel, sess *Session, onBye func()) {
	label := dc.Label()
	proxy := sess.proxy

	dc.OnOpen(func() {
		log.Printf("[DC:%s] ✓ Opened", label)
		proxy.SetDataDC(dc)
	})

	dc.OnClose(func() {
		log.Printf("[DC:%s] Closed — cancelling all active requests", label)
		if proxy != nil {
			proxy.CancelAll()
		}
	})

	dc.OnError(func(err error) {
		log.Printf("[DC:%s] Error: %v", label, err)
	})

	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		sess.lastActivity = time.Now()
		if msg.IsString {
			handleTextMessage(dc, label, string(msg.Data), proxy, onBye)
		} else if proxy != nil {
			proxy.HandleBinary(msg.Data)
		}
	})
}

func setupDataChannel(dc *webrtc.DataChannel, sess *Session, onBye func()) {
	label := dc.Label()
	proxy := sess.proxy

	dc.OnOpen(func() {
		log.Printf("[DC:%s] ✓ Opened", label)
	})

	dc.OnClose(func() {
		log.Printf("[DC:%s] Closed — cancelling all active requests", label)
		if proxy != nil {
			proxy.CancelAll()
		}
	})

	dc.OnError(func(err error) {
		log.Printf("[DC:%s] Error: %v", label, err)
	})

	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		sess.lastActivity = time.Now()
		if msg.IsString {
			handleTextMessage(dc, label, string(msg.Data), proxy, onBye)
		} else {
			if proxy != nil {
				proxy.HandleBinary(msg.Data)
			} else {
				log.Printf("[DC:%s] Binary: %d bytes", label, len(msg.Data))
			}
		}
	})
}

// Text message handler.

func handleTextMessage(dc *webrtc.DataChannel, label, text string, proxy *Proxy, onBye func()) {
	display := text
	if len(display) > 200 {
		display = display[:200] + "…"
	}
	logv("[DC:%s] → %s", label, display)

	// Plain-text "ping".
	if text == "ping" {
		pong, _ := json.Marshal(map[string]string{"type": "pong"})
		if err := dc.SendText(string(pong)); err != nil {
			log.Printf("[DC:%s] pong send error: %v", label, err)
		} else {
			logv("[DC:%s] ← pong (plain)", label)
		}
		return
	}

	// JSON messages.
	var msg map[string]interface{}
	if err := json.Unmarshal([]byte(text), &msg); err != nil {
		log.Printf("[DC:%s] JSON parse error: %v | raw: %s", label, err, logRaw(display))
		return
	}

	msgType, _ := msg["type"].(string)

	if proxy != nil && (strings.HasPrefix(msgType, "http_") || msgType == "chunk") {
		proxy.HandleText(dc, text)
		return
	}

	switch msgType {
	case "ping":
		reqID, _ := msg["req_id"].(string)
		pong := map[string]interface{}{"type": "pong"}
		if reqID != "" {
			pong["req_id"] = reqID
		}
		pongJSON, _ := json.Marshal(pong)
		if err := dc.SendText(string(pongJSON)); err != nil {
			log.Printf("[DC:%s] pong send error: %v", label, err)
		} else {
			logv("[DC:%s] ← pong (req_id=%q)", label, reqID)
		}

	case "bye":
		log.Printf("[DC:%s] Received 'bye' — closing session gracefully", label)
		if onBye != nil {
			onBye()
		}

	case "switch_data_dc":
		// Move responses to the direct upgrade connection once idle.
		if proxy != nil {
			log.Printf("[DC:%s] switch_data_dc — activating P2P data plane when idle", label)
			go proxy.ActivateUpgradeWhenIdle()
		}

	default:
		log.Printf("[DC:%s] Unhandled type=%q", label, msgType)
	}
}

// Helpers.

func logICEConnectionType(pc *webrtc.PeerConnection) string {
	statsReport := pc.GetStats()

	var localID, remoteID string
	for _, s := range statsReport {
		if pair, ok := s.(webrtc.ICECandidatePairStats); ok && pair.Nominated {
			localID = pair.LocalCandidateID
			remoteID = pair.RemoteCandidateID
			break
		}
	}
	if localID == "" {
		log.Printf("[WebRTC] ★ Connection type: unknown (no nominated pair in stats)")
		return "p2p"
	}

	localType, remoteType := "unknown", "unknown"
	localAddr, remoteAddr := "", ""
	if s, ok := statsReport[localID]; ok {
		if c, ok := s.(webrtc.ICECandidateStats); ok {
			localType = c.CandidateType.String()
			localAddr = c.IP
		}
	}
	if s, ok := statsReport[remoteID]; ok {
		if c, ok := s.(webrtc.ICECandidateStats); ok {
			remoteType = c.CandidateType.String()
			remoteAddr = c.IP
		}
	}

	connLabel := "DIRECT P2P"
	connType := "p2p"
	if localType == "relay" || remoteType == "relay" {
		connLabel = "RELAY (TURN)"
		connType = "relay"
	} else if localType == "srflx" || remoteType == "srflx" ||
		localType == "prflx" || remoteType == "prflx" {
		connLabel = "P2P (STUN NAT)"
	}
	log.Printf("[WebRTC] ★ %s | local=%s(%s) remote=%s(%s)",
		connLabel, localType, logAddr(localAddr), remoteType, logAddr(remoteAddr))
	return connType
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
