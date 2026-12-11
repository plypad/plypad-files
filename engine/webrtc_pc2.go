// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

// Auxiliary peer connections that carry parallel upload traffic for a session.

import (
	"fmt"
	"log"
	"net"
	"strings"
	"time"

	"github.com/pion/webrtc/v3"
)

// numAuxPC is the number of auxiliary peer connections per session.
const numAuxPC = 3

// auxConn is one auxiliary peer connection slot of a Session.
type auxConn struct {
	pc                *webrtc.PeerConnection
	gen               uint64 // detect superseded offers for this aux slot
	pendingCandidates []webrtc.ICECandidateInit
}

// auxSuffix returns the reqID suffix for aux index idx ("::d2".."::d4").
func auxSuffix(idx int) string { return fmt.Sprintf("::d%d", idx+2) }

// auxIndexFromReqID maps a reqID's "::d{N}" suffix back to an aux index, or -1.
func auxIndexFromReqID(reqID string) int {
	for idx := 0; idx < numAuxPC; idx++ {
		if strings.HasSuffix(reqID, auxSuffix(idx)) {
			return idx
		}
	}
	return -1
}

// HandleOfferAux negotiates auxiliary peer connection idx for an existing session.
func (h *WebRTCHandler) HandleOfferAux(idx int, offerSDP, reqID, senderEmail string) {
	if idx < 0 || idx >= numAuxPC {
		log.Printf("[WebRTCaux] bad aux index %d (reqID=%q) — ignored", idx, reqID)
		return
	}
	pcNum := idx + 2
	parentReq := strings.TrimSuffix(reqID, auxSuffix(idx))
	parentKey := sessionKey(parentReq, senderEmail)

	h.mu.Lock()
	sess, ok := h.sessions[parentKey]
	if !ok || sess.pc == nil {
		h.mu.Unlock()
		log.Printf("[WebRTC%d] offer for unknown/dead session %q — ignored", pcNum, parentKey)
		return
	}
	if !auxSenderAllowed(sess, senderEmail) {
		h.mu.Unlock()
		log.Printf("[WebRTC%d] offer for session %q from another sender %q: refused", pcNum, parentKey, logWho(senderEmail))
		return
	}
	// A new offer replaces the previous connection in this slot.
	if sess.aux[idx].pc != nil {
		old := sess.aux[idx].pc
		sess.aux[idx].pc = nil
		go old.Close()
	}
	sess.aux[idx].gen++
	gen := sess.aux[idx].gen
	sess.aux[idx].pendingCandidates = nil
	h.mu.Unlock()

	log.Printf("[WebRTC%d] Handling offer (parent=%q)", pcNum, parentKey)

	se := webrtc.SettingEngine{}
	se.SetNetworkTypes(iceNetworkTypes())
	se.SetIPFilter(pc2IPFilter)
	se.SetInterfaceFilter(pc2InterfaceFilter)
	se.SetRelayAcceptanceMinWait(4 * time.Second)
	se.SetSCTPMaxReceiveBufferSize(8 * 1024 * 1024)
	se.EnableSCTPZeroChecksum(true)
	api := webrtc.NewAPI(webrtc.WithSettingEngine(se))

	pc, err := api.NewPeerConnection(webrtc.Configuration{
		ICEServers:           buildICEServers(h.cfg),
		ICECandidatePoolSize: 15,
	})
	if err != nil {
		log.Printf("[WebRTC%d] NewPeerConnection error: %v", pcNum, err)
		return
	}

	// Release the slot when the connection fails or closes.
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		log.Printf("[WebRTC%d] [%s] ConnectionState → %s", pcNum, parentKey, st.String())
		if st == webrtc.PeerConnectionStateConnected {
			if sess != nil && sess.proxy != nil {
				sess.proxy.SetAuxConnType(idx, logICEConnectionType(pc))
			}
		}
		if st == webrtc.PeerConnectionStateFailed || st == webrtc.PeerConnectionStateClosed {
			h.mu.Lock()
			if s, ok := h.sessions[parentKey]; ok && s.aux[idx].pc == pc {
				s.aux[idx].pc = nil
			}
			h.mu.Unlock()
			if sess != nil && sess.proxy != nil {
				sess.proxy.SetAuxConnType(idx, "")
			}
			go pc.Close()
		}
	})

	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		log.Printf("[WebRTC%d] DataChannel '%s' opened [parent=%s]", pcNum, dc.Label(), parentKey)
		setupUploadOnlyChannel(dc, sess)
		if sess != nil && sess.proxy != nil {
			sess.proxy.SetDataDCAux(idx, dc)
		}
	})

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  offerSDP,
	}); err != nil {
		log.Printf("[WebRTC%d] SetRemoteDescription error: %v", pcNum, err)
		pc.Close()
		return
	}

	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		log.Printf("[WebRTC%d] CreateAnswer error: %v", pcNum, err)
		pc.Close()
		return
	}
	gatherDone := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		log.Printf("[WebRTC%d] SetLocalDescription error: %v", pcNum, err)
		pc.Close()
		return
	}
	select {
	case <-gatherDone:
	case <-time.After(8 * time.Second):
		log.Printf("[WebRTC%d] ICE gathering timeout (8s) — sending partial answer", pcNum)
	}

	// Publish the connection and apply buffered candidates.
	h.mu.Lock()
	s, ok := h.sessions[parentKey]
	if !ok || s.aux[idx].gen != gen {
		h.mu.Unlock()
		log.Printf("[WebRTC%d] session %q gone/superseded during negotiation — closing", pcNum, parentKey)
		pc.Close()
		return
	}
	if s.aux[idx].pc != nil {
		old := s.aux[idx].pc
		s.aux[idx].pc = nil
		go old.Close()
	}
	s.aux[idx].pc = pc
	pending := s.aux[idx].pendingCandidates
	s.aux[idx].pendingCandidates = nil
	h.mu.Unlock()

	for _, c := range pending {
		if err := pc.AddICECandidate(c); err != nil {
			log.Printf("[WebRTC%d] buffered candidate error: %v", pcNum, err)
		}
	}

	answerType := fmt.Sprintf("webrtc_answer%d", pcNum)
	if err := h.agent.SendAnswer(sanitizeSDPCandidates(pc.LocalDescription().SDP), reqID, answerType); err != nil {
		log.Printf("[WebRTC%d] SendAnswer error: %v", pcNum, err)
		pc.Close()
		h.mu.Lock()
		if s, ok := h.sessions[parentKey]; ok && s.aux[idx].pc == pc {
			s.aux[idx].pc = nil
		}
		h.mu.Unlock()
		return
	}
	log.Printf("[WebRTC%d] Answer sent for parent %q", pcNum, parentKey)
}

// AddCandidateAux routes a browser ICE candidate to auxiliary peer connection idx.
func (h *WebRTCHandler) AddCandidateAux(idx int, reqID, candidate, sdpMid string, sdpMLineIndex uint16) {
	if idx < 0 || idx >= numAuxPC {
		log.Printf("[WebRTCaux] bad aux index %d for candidate (reqID=%q), dropped", idx, reqID)
		return
	}
	pcNum := idx + 2
	parentKey := strings.TrimSuffix(reqID, auxSuffix(idx))
	init := webrtc.ICECandidateInit{
		Candidate:     candidate,
		SDPMid:        &sdpMid,
		SDPMLineIndex: &sdpMLineIndex,
	}

	h.mu.Lock()
	sess, ok := h.sessions[parentKey]
	if !ok {
		h.mu.Unlock()
		log.Printf("[WebRTC%d] No session for candidate (reqID=%q), dropped", pcNum, reqID)
		return
	}
	if sess.aux[idx].pc == nil {
		// Still negotiating: buffer the candidate.
		sess.aux[idx].pendingCandidates = append(sess.aux[idx].pendingCandidates, init)
		h.mu.Unlock()
		return
	}
	pc := sess.aux[idx].pc
	h.mu.Unlock()

	if err := pc.AddICECandidate(init); err != nil {
		log.Printf("[WebRTC%d] AddICECandidate error: %v", pcNum, err)
	}
}

// setupUploadOnlyChannel connects an auxiliary data channel to the session's proxy.
func setupUploadOnlyChannel(dc *webrtc.DataChannel, sess *Session) {
	label := dc.Label()
	proxy := sess.proxy

	dc.OnOpen(func() {
		log.Printf("[DC:%s] ✓ Opened (aux upload channel)", label)
	})
	dc.OnClose(func() {
		log.Printf("[DC:%s] Closed (aux) — PC1 requests unaffected", label)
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

// closeAux closes all auxiliary and upgrade peer connections. Caller holds h.mu.
func (s *Session) closeAux() {
	for i := range s.aux {
		if s.aux[i].pc != nil {
			pc := s.aux[i].pc
			s.aux[i].pc = nil
			go pc.Close()
		}
		s.aux[i].pendingCandidates = nil
	}
	s.closeUp()
}

// pc2IPFilter and pc2InterfaceFilter match the filters used in HandleOffer.
func pc2IPFilter(ip net.IP) bool {
	if ip.To4() != nil {
		return true
	}
	return ip.IsGlobalUnicast() && !ip.IsPrivate()
}

func pc2InterfaceFilter(name string) bool {
	for _, p := range []string{"docker", "br-", "veth", "virbr", "vmnet"} {
		if strings.HasPrefix(name, p) {
			return false
		}
	}
	return true
}
