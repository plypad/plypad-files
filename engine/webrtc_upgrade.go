// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

// Background peer connection that moves a relayed session's data channel to a direct path.

import (
	"log"
	"strings"
	"time"

	"github.com/pion/webrtc/v3"
)

// upgradeSuffix is the reqID suffix used for upgrade connection signaling.
const upgradeSuffix = "::up"

// upgradeConn is the upgrade peer connection slot of a Session.
type upgradeConn struct {
	pc                *webrtc.PeerConnection
	gen               uint64
	pendingCandidates []webrtc.ICECandidateInit
}

// buildICEServersSTUNOnly returns the STUN servers from buildICEServers without TURN.
func buildICEServersSTUNOnly() []webrtc.ICEServer {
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

// HandleOfferUp negotiates the STUN-only upgrade peer connection for an existing session.
func (h *WebRTCHandler) HandleOfferUp(offerSDP, reqID, senderEmail string) {
	parentReq := strings.TrimSuffix(reqID, upgradeSuffix)
	parentKey := sessionKey(parentReq, senderEmail)

	h.mu.Lock()
	sess, ok := h.sessions[parentKey]
	if !ok || sess.pc == nil {
		h.mu.Unlock()
		log.Printf("[WebRTCup] offer for unknown/dead session %q — ignored", parentKey)
		return
	}
	if !auxSenderAllowed(sess, senderEmail) {
		h.mu.Unlock()
		log.Printf("[WebRTCup] offer for session %q from another sender %q: refused", parentKey, logWho(senderEmail))
		return
	}
	// A new offer replaces the previous upgrade connection.
	if sess.pcUp.pc != nil {
		old := sess.pcUp.pc
		sess.pcUp.pc = nil
		if sess.proxy != nil {
			sess.proxy.ClearUpgrade()
		}
		go old.Close()
	}
	sess.pcUp.gen++
	gen := sess.pcUp.gen
	sess.pcUp.pendingCandidates = nil
	h.mu.Unlock()

	log.Printf("[WebRTCup] Handling offer (parent=%q)", parentKey)

	se := webrtc.SettingEngine{}
	se.SetNetworkTypes(iceNetworkTypes())
	se.SetIPFilter(pc2IPFilter)
	se.SetInterfaceFilter(pc2InterfaceFilter)
	se.SetRelayAcceptanceMinWait(4 * time.Second)
	se.SetSCTPMaxReceiveBufferSize(16 * 1024 * 1024)
	se.EnableSCTPZeroChecksum(true)
	api := webrtc.NewAPI(webrtc.WithSettingEngine(se))

	pc, err := api.NewPeerConnection(webrtc.Configuration{
		ICEServers:           buildICEServersSTUNOnly(),
		ICECandidatePoolSize: 15,
	})
	if err != nil {
		log.Printf("[WebRTCup] NewPeerConnection error: %v", err)
		return
	}

	// On failure or close, release the slot and switch back to the original channel.
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		log.Printf("[WebRTCup] [%s] ConnectionState → %s", parentKey, st.String())
		if st == webrtc.PeerConnectionStateFailed || st == webrtc.PeerConnectionStateClosed {
			h.mu.Lock()
			if s, ok := h.sessions[parentKey]; ok && s.pcUp.pc == pc {
				s.pcUp.pc = nil
				if s.proxy != nil {
					s.proxy.ClearUpgrade()
				}
			}
			h.mu.Unlock()
			go pc.Close()
		}
	})

	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		log.Printf("[WebRTCup] DataChannel '%s' opened [parent=%s]", dc.Label(), parentKey)
		setupUpgradeChannel(dc, sess)
	})

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  offerSDP,
	}); err != nil {
		log.Printf("[WebRTCup] SetRemoteDescription error: %v", err)
		pc.Close()
		return
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		log.Printf("[WebRTCup] CreateAnswer error: %v", err)
		pc.Close()
		return
	}
	gatherDone := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		log.Printf("[WebRTCup] SetLocalDescription error: %v", err)
		pc.Close()
		return
	}
	select {
	case <-gatherDone:
	case <-time.After(8 * time.Second):
		log.Printf("[WebRTCup] ICE gathering timeout (8s) — sending partial answer")
	}

	// Publish the connection and apply buffered candidates.
	h.mu.Lock()
	s, ok := h.sessions[parentKey]
	if !ok || s.pcUp.gen != gen {
		h.mu.Unlock()
		log.Printf("[WebRTCup] session %q gone/superseded during negotiation — closing", parentKey)
		pc.Close()
		return
	}
	if s.pcUp.pc != nil {
		old := s.pcUp.pc
		s.pcUp.pc = nil
		go old.Close()
	}
	s.pcUp.pc = pc
	pending := s.pcUp.pendingCandidates
	s.pcUp.pendingCandidates = nil
	h.mu.Unlock()

	for _, c := range pending {
		if err := pc.AddICECandidate(c); err != nil {
			log.Printf("[WebRTCup] buffered candidate error: %v", err)
		}
	}

	if err := h.agent.SendAnswer(sanitizeSDPCandidates(pc.LocalDescription().SDP), reqID, "webrtc_answer_up"); err != nil {
		log.Printf("[WebRTCup] SendAnswer error: %v", err)
		pc.Close()
		h.mu.Lock()
		if s, ok := h.sessions[parentKey]; ok && s.pcUp.pc == pc {
			s.pcUp.pc = nil
			if s.proxy != nil {
				s.proxy.ClearUpgrade()
			}
		}
		h.mu.Unlock()
		return
	}
	log.Printf("[WebRTCup] Answer sent for parent %q", parentKey)
}

// AddCandidateUp routes a browser ICE candidate to the session's upgrade PC.
func (h *WebRTCHandler) AddCandidateUp(reqID, candidate, sdpMid string, sdpMLineIndex uint16) {
	parentKey := strings.TrimSuffix(reqID, upgradeSuffix)
	init := webrtc.ICECandidateInit{
		Candidate:     candidate,
		SDPMid:        &sdpMid,
		SDPMLineIndex: &sdpMLineIndex,
	}

	h.mu.Lock()
	sess, ok := h.sessions[parentKey]
	if !ok {
		h.mu.Unlock()
		log.Printf("[WebRTCup] No session for candidate (reqID=%q), dropped", reqID)
		return
	}
	if sess.pcUp.pc == nil {
		// Still negotiating: buffer the candidate.
		sess.pcUp.pendingCandidates = append(sess.pcUp.pendingCandidates, init)
		h.mu.Unlock()
		return
	}
	pc := sess.pcUp.pc
	h.mu.Unlock()

	if err := pc.AddICECandidate(init); err != nil {
		log.Printf("[WebRTCup] AddICECandidate error: %v", err)
	}
}

// setupUpgradeChannel registers the upgrade data channel with the session's proxy.
func setupUpgradeChannel(dc *webrtc.DataChannel, sess *Session) {
	label := dc.Label()
	proxy := sess.proxy

	dc.OnOpen(func() {
		log.Printf("[DC:%s] ✓ Opened (P2P upgrade) — registered, INERT until switch", label)
		if proxy != nil {
			proxy.RegisterUpgradeDC(dc)
		}
	})
	dc.OnClose(func() {
		log.Printf("[DC:%s] Closed (upgrade) — reverting data plane to relay", label)
		if proxy != nil {
			proxy.ClearUpgrade()
		}
	})
	dc.OnError(func(err error) {
		log.Printf("[DC:%s] Error: %v", label, err)
	})
	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		sess.lastActivity = time.Now()
		if msg.IsString {
			handleTextMessage(dc, label, string(msg.Data), proxy, func() {})
		} else if proxy != nil {
			proxy.HandleBinary(msg.Data)
		}
	})
}

// closeUp closes the upgrade peer connection, if any. Caller holds h.mu.
func (s *Session) closeUp() {
	if s.pcUp.pc != nil {
		pc := s.pcUp.pc
		s.pcUp.pc = nil
		if s.proxy != nil {
			s.proxy.ClearUpgrade()
		}
		go pc.Close()
	}
	s.pcUp.pendingCandidates = nil
}
