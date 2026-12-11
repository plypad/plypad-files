// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// wsPingEvery is the WebSocket ping interval.
var wsPingEvery = 30 * time.Second

// Signaling message types.

type SignalMessage struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
	ReqID   string          `json:"req_id,omitempty"`
}

type PollResponse struct {
	Messages []SignalMessage `json:"messages"`
}

// SessionDisconnectPayload asks to close a session by ID.
type SessionDisconnectPayload struct {
	ID     string `json:"id"`
	Sender struct {
		Email string `json:"email"`
		Name  string `json:"name"`
	} `json:"sender"`
}

// OfferPayload is what the browser puts in payload when it sends webrtc_offer.
type OfferPayload struct {
	Type   string `json:"type"`
	SDP    string `json:"sdp"`
	ReqID  string `json:"req_id,omitempty"`
	Sender struct {
		ID    string `json:"id"`
		Email string `json:"email"`
		Name  string `json:"name"`
	} `json:"sender"`
}

// CandidatePayload is the trickle ICE candidate sent by the browser.
type CandidatePayload struct {
	Candidate     string `json:"candidate"`
	SDPMid        string `json:"sdpMid"`
	SDPMLineIndex uint16 `json:"sdpMLineIndex"`
}

// Agent.

type Agent struct {
	cfg     Config
	client  *http.Client // signaling/heartbeat (30s timeout)
	handler *WebRTCHandler

	// WebSocket state
	wsConn *websocket.Conn
	wsMu   sync.Mutex
}

func NewAgent(cfg Config) *Agent {
	// Heartbeat/signaling transport without keep-alives, so it recovers after network changes.
	hbTransport := http.DefaultTransport.(*http.Transport).Clone()
	hbTransport.DisableKeepAlives = true

	a := &Agent{
		cfg: cfg,
		client: &http.Client{
			Timeout:   30 * time.Second,
			Transport: hbTransport,
		},
	}
	a.handler = NewWebRTCHandler(cfg, a)
	return a
}

func (a *Agent) Run() {
	go a.heartbeatLoop()
	go ipv6HealthLoop() // periodic IPv6 health probe

	// WS-first with HTTP polling fallback
	for {
		err := a.wsLoop()
		if err != nil {
			log.Printf("[WS] Disconnected: %v — falling back to HTTP polling for 30s", err)
		}
		a.pollLoopTimed(30 * time.Second)
	}
}

// Heartbeat.

func (a *Agent) heartbeatLoop() {
	a.sendHeartbeat() // send immediately on start
	for {
		time.Sleep(30 * time.Second)
		a.sendHeartbeat()
	}
}

func (a *Agent) sendHeartbeat() {
	lanIPs := getLanIPs()
	payload := map[string]interface{}{
		"device_id":     a.cfg.DeviceID,
		"device_secret": a.cfg.DeviceSecret,
		"lan_ips":       lanIPs,
	}
	body, _ := json.Marshal(payload)
	resp, err := a.postJSON("/api/device/sync", body)
	if err != nil {
		log.Printf("[Heartbeat] Error: %v", err)
		return
	}
	defer resp.Body.Close()
	if agentQuiet {
		log.Printf("[Heartbeat] Status: %d", resp.StatusCode)
	} else {
		log.Printf("[Heartbeat] Status: %d  LAN IPs: %v", resp.StatusCode, lanIPs)
	}
}

// getLanIPs returns real LAN IPv4 addresses formatted as http://IP:5000.
// Filters out virtual interfaces (VirtualBox, WSL, Docker, Hyper-V).
func getLanIPs() []string {
	var ips []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return ips
	}

	// Known virtual interface name prefixes to skip
	virtualPrefixes := []string{
		"vbox", "virtualbox", "vmnet", "vmware",
		"veth", "docker", "br-",
		"vEthernet", "WSL",
	}

	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}

		// Skip virtual interfaces by name
		nameLower := strings.ToLower(iface.Name)
		skip := false
		for _, prefix := range virtualPrefixes {
			if strings.Contains(nameLower, strings.ToLower(prefix)) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}

		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() || ip.To4() == nil {
				continue
			}
			if skipVirtualSubnet(runtime.GOOS, ip.To4()) {
				continue
			}
			ips = append(ips, fmt.Sprintf("http://%s:5000", ip.String()))
		}
	}
	return ips
}

// skipVirtualSubnet reports whether ip is in a well-known virtual adapter subnet.
// 172.16.0.0/12 is skipped only on non-Linux systems.
func skipVirtualSubnet(goos string, b net.IP) bool {
	if goos != "linux" && b[0] == 172 && b[1] >= 16 && b[1] <= 31 {
		return true
	}
	return b[0] == 192 && b[1] == 168 && b[2] == 56
}

// WebSocket signaling.

func (a *Agent) wsURL() string {
	base := a.cfg.VPSURL
	ws := strings.Replace(base, "https://", "wss://", 1)
	ws = strings.Replace(ws, "http://", "ws://", 1)
	return fmt.Sprintf("%s/ws/signal/device?device_id=%s&device_secret=%s",
		ws, url.QueryEscape(a.cfg.DeviceID), url.QueryEscape(a.cfg.DeviceSecret))
}

func (a *Agent) wsLoop() error {
	wsURL := a.wsURL()
	log.Printf("[WS] Connecting to %s", strings.Split(wsURL, "?")[0])

	dialer := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
	}

	conn, _, err := dialer.Dial(wsURL, nil)
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}

	a.wsMu.Lock()
	a.wsConn = conn
	a.wsMu.Unlock()

	defer func() {
		conn.Close()
		a.wsMu.Lock()
		a.wsConn = nil
		a.wsMu.Unlock()
	}()

	log.Printf("[WS] Connected!")

	// Ping/pong keepalive
	conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	conn.SetPongHandler(func(string) error {
		conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		return nil
	})

	// Ping ticker goroutine
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(wsPingEvery)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				a.wsMu.Lock()
				c := a.wsConn
				a.wsMu.Unlock()
				if c == nil {
					return
				}
				if err := c.WriteControl(
					websocket.PingMessage, nil,
					time.Now().Add(5*time.Second),
				); err != nil {
					return
				}
			}
		}
	}()
	defer close(done)

	// Read loop
	for {
		_, message, err := conn.ReadMessage()
		if err != nil {
			return fmt.Errorf("read: %w", err)
		}

		var msg SignalMessage
		if err := json.Unmarshal(message, &msg); err != nil {
			log.Printf("[WS] Bad message: %v", err)
			continue
		}

		a.handleMessage(msg)
	}
}

// wsSend sends a message via WebSocket if connected, otherwise falls back to HTTP.
func (a *Agent) wsSend(msgType, reqID string, payload interface{}) error {
	a.wsMu.Lock()
	conn := a.wsConn
	a.wsMu.Unlock()

	if conn != nil {
		msg := map[string]interface{}{
			"type":    msgType,
			"payload": payload,
		}
		if reqID != "" {
			msg["req_id"] = reqID
		}
		data, _ := json.Marshal(msg)

		a.wsMu.Lock()
		err := conn.WriteMessage(websocket.TextMessage, data)
		a.wsMu.Unlock()

		if err == nil {
			logv("[WS] Sent type=%q (req_id=%q)", msgType, reqID)
			return nil
		}
		log.Printf("[WS] Send failed, falling back to HTTP: %v", err)
	}

	// HTTP fallback
	return a.sendSignalHTTP(msgType, reqID, payload)
}

// sendSignalHTTP sends a signaling message via HTTP POST (fallback path).
func (a *Agent) sendSignalHTTP(msgType, reqID string, payload interface{}) error {
	msg := map[string]interface{}{
		"device_id":     a.cfg.DeviceID,
		"device_secret": a.cfg.DeviceSecret,
		"type":          msgType,
		"payload":       payload,
	}
	if reqID != "" {
		msg["req_id"] = reqID
	}

	body, _ := json.Marshal(msg)
	resp, err := a.postJSON("/api/signal/send", body)
	if err != nil {
		return fmt.Errorf("http: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 201 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("status %d: %s", resp.StatusCode, string(b))
	}

	logv("[Signal] Sent via HTTP type=%q (req_id=%q)", msgType, reqID)
	return nil
}

// Polling loop (fallback).

// pollLoopTimed runs HTTP polling for a fixed duration, then returns.
func (a *Agent) pollLoopTimed(duration time.Duration) {
	deadline := time.Now().Add(duration)
	logv("[Poll] HTTP fallback for %s", duration)
	for time.Now().Before(deadline) {
		msgs, err := a.poll()
		if err != nil {
			log.Printf("[Poll] Error: %v — retrying in 2s", err)
			time.Sleep(2 * time.Second)
			continue
		}
		for _, msg := range msgs {
			a.handleMessage(msg)
		}
		if len(msgs) == 0 {
			time.Sleep(1 * time.Second)
		}
	}
}

func (a *Agent) poll() ([]SignalMessage, error) {
	payload := map[string]string{
		"device_id":     a.cfg.DeviceID,
		"device_secret": a.cfg.DeviceSecret,
	}
	body, _ := json.Marshal(payload)

	resp, err := a.postJSON("/api/signal/poll", body)
	if err != nil {
		return nil, fmt.Errorf("http: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("status %d: %s", resp.StatusCode, string(b))
	}

	var result PollResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return result.Messages, nil
}

// Message dispatch.

func (a *Agent) handleMessage(msg SignalMessage) {
	logv("[Signal] Received type=%q", msg.Type)

	// Reject signals that fail the origin check.
	if why := forgedSignal(msg); why != "" {
		log.Printf("[Signal] %s refused: %s", msg.Type, why)
		return
	}
	// Skip signals that were already processed.
	if signalRepeat(msg) {
		return
	}

	switch msg.Type {
	case "webrtc_offer", "offer":
		var offer OfferPayload
		if err := json.Unmarshal(msg.Payload, &offer); err != nil {
			log.Printf("[Signal] Bad offer payload: %v", err)
			return
		}

		// req_id may be at top-level or inside payload
		reqID := msg.ReqID
		if reqID == "" {
			reqID = offer.ReqID
		}

		name := offer.Sender.Name
		email := offer.Sender.Email
		senderDisplay := name
		if senderDisplay == "" {
			senderDisplay = email
		}
		if senderDisplay == "" {
			senderDisplay = "unknown"
		}
		logv("[Signal] Offer from name=%q email=%q (req_id=%q)", name, email, reqID)

		// "webrtc_offer" is answered with "webrtc_answer", "offer" with "answer".
		answerType := "answer"
		if msg.Type == "webrtc_offer" {
			answerType = "webrtc_answer"
		}
		senderAuth := email
		if senderAuth == "" {
			senderAuth = senderWithoutEmail(senderDisplay)
		}
		go a.handler.HandleOffer(offer.SDP, reqID, answerType, senderAuth, senderDisplay)

	case "candidate", "webrtc_candidate":
		var c CandidatePayload
		if err := json.Unmarshal(msg.Payload, &c); err != nil {
			log.Printf("[Signal] Bad candidate payload: %v", err)
			return
		}
		if c.Candidate != "" {
			a.handler.AddCandidate(msg.ReqID, c.Candidate, c.SDPMid, c.SDPMLineIndex)
		}

	case "webrtc_offer2", "webrtc_offer3", "webrtc_offer4":
		// Auxiliary upload connection for an existing session (reqID ends with "::d{N}").
		var offerN OfferPayload
		if err := json.Unmarshal(msg.Payload, &offerN); err != nil {
			log.Printf("[Signal] Bad %s payload: %v", msg.Type, err)
			return
		}
		reqIDN := msg.ReqID
		if reqIDN == "" {
			reqIDN = offerN.ReqID
		}
		idx := auxIndexFromReqID(reqIDN)
		if idx < 0 {
			log.Printf("[Signal] %s reqID %q has no ::d{N} suffix — ignored", msg.Type, reqIDN)
			return
		}
		go a.handler.HandleOfferAux(idx, offerN.SDP, reqIDN, offerN.Sender.Email)

	case "webrtc_candidate2", "webrtc_candidate3", "webrtc_candidate4":
		var cN CandidatePayload
		if err := json.Unmarshal(msg.Payload, &cN); err != nil {
			log.Printf("[Signal] Bad %s payload: %v", msg.Type, err)
			return
		}
		if cN.Candidate != "" {
			idx := auxIndexFromReqID(msg.ReqID)
			if idx < 0 {
				log.Printf("[Signal] %s reqID %q has no ::d{N} suffix — ignored", msg.Type, msg.ReqID)
				return
			}
			a.handler.AddCandidateAux(idx, msg.ReqID, cN.Candidate, cN.SDPMid, cN.SDPMLineIndex)
		}

	case "webrtc_offer_up":
		// Relay to P2P upgrade connection for an existing session.
		var offerUp OfferPayload
		if err := json.Unmarshal(msg.Payload, &offerUp); err != nil {
			log.Printf("[Signal] Bad %s payload: %v", msg.Type, err)
			return
		}
		reqIDUp := msg.ReqID
		if reqIDUp == "" {
			reqIDUp = offerUp.ReqID
		}
		go a.handler.HandleOfferUp(offerUp.SDP, reqIDUp, offerUp.Sender.Email)

	case "webrtc_candidate_up":
		var cUp CandidatePayload
		if err := json.Unmarshal(msg.Payload, &cUp); err != nil {
			log.Printf("[Signal] Bad %s payload: %v", msg.Type, err)
			return
		}
		if cUp.Candidate != "" {
			a.handler.AddCandidateUp(msg.ReqID, cUp.Candidate, cUp.SDPMid, cUp.SDPMLineIndex)
		}

	case "session_disconnect":
		var sd SessionDisconnectPayload
		if err := json.Unmarshal(msg.Payload, &sd); err != nil {
			log.Printf("[Signal] Bad session_disconnect payload: %v", err)
			return
		}
		id := strings.TrimSpace(sd.ID)
		if id == "" {
			id = msg.ReqID
		}
		if id == "" {
			log.Printf("[Signal] session_disconnect without id — ignored")
			return
		}
		who := sd.Sender.Email
		if who == "" {
			who = sd.Sender.Name
		}
		if who == "" {
			who = "unknown"
		}
		allowed, closed := a.handler.CloseSessionAs(id, sd.Sender.Email)
		if !allowed {
			return
		}
		log.Printf("[Signal] session_disconnect id=%q by=%q closed=%v", id, logWho(who), closed)

	default:
		log.Printf("[Signal] Unhandled message type: %q", msg.Type)
	}
}

// Send answer.

// SendAnswerPayload sends an answer with an arbitrary payload, such as a "busy" reply.
func (a *Agent) SendAnswerPayload(payload map[string]interface{}, reqID, answerType string) error {
	return a.wsSend(answerType, reqID, payload)
}

// SendAnswer sends the WebRTC answer SDP via WS, falling back to HTTP.
func (a *Agent) SendAnswer(sdp, reqID, answerType string) error {
	payload := map[string]string{
		"type": "answer",
		"sdp":  sdp,
	}
	return a.wsSend(answerType, reqID, payload)
}

// HTTP helper.

func (a *Agent) postJSON(path string, body []byte) (*http.Response, error) {
	return a.client.Post(
		a.cfg.VPSURL+path,
		"application/json",
		bytes.NewReader(body),
	)
}
