// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pion/webrtc/v3"
)

const (
	proxyMaxBuffered = 4 * 1024 * 1024 // max early body bytes buffered per request
	proxyChunkSize   = 32 * 1024       // payload bytes per frame
)

// Proxy forwards HTTP requests received over WebRTC data channels to the local file server.
type Proxy struct {
	baseURL  string
	deviceID string
	client   *http.Client

	mu          sync.Mutex
	pending     map[string]*pendingReq
	chunks      map[string]*chunkAssembly
	bodyBuffer  map[string][]byte
	cancels     map[string]context.CancelFunc
	deferredEnd map[string]*webrtc.DataChannel // stream_end received before stream_start
	// Requested download stripe channel count per request.
	dlStripeReq map[string]int

	dataMu sync.RWMutex
	dataDC *webrtc.DataChannel
	// Upgrade data channel (inactive until switched) and the active override.
	upgradeDC      *webrtc.DataChannel
	dataDCOverride *webrtc.DataChannel

	// Auxiliary data channels used for download striping.
	auxDC [numAuxPC]*webrtc.DataChannel
	// Connection type of each auxiliary channel.
	auxConnType [numAuxPC]string

	pcMu sync.RWMutex
	pc   *webrtc.PeerConnection

	senderEmail string
	senderName  string
	connType    string
	handler     *WebRTCHandler // back-reference for session listing

	drainMu sync.Mutex
	drainCh chan struct{} // signaled when the send buffer drains
}

// ActiveRequestCount returns the number of in-flight proxied requests.
func (p *Proxy) ActiveRequestCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.cancels)
}

// CancelAll cancels all in-flight requests and clears pending state.
func (p *Proxy) CancelAll() {
	p.mu.Lock()
	count := len(p.cancels)
	for reqID, cancel := range p.cancels {
		cancel()
		delete(p.cancels, reqID)
	}
	for k, req := range p.pending {
		if req.pipeW != nil {
			req.pipeW.Close()
		}
		delete(p.pending, k)
	}
	for k := range p.bodyBuffer {
		delete(p.bodyBuffer, k)
	}
	for k := range p.deferredEnd {
		delete(p.deferredEnd, k)
	}
	for k := range p.chunks {
		delete(p.chunks, k)
	}
	for k := range p.dlStripeReq {
		delete(p.dlStripeReq, k)
	}
	p.mu.Unlock()

	p.drainMu.Lock()
	p.drainCh = nil
	p.drainMu.Unlock()

	if count > 0 {
		log.Printf("[Proxy] CancelAll: cancelled %d active request(s)", count)
	}
}

func (p *Proxy) SetSenderEmail(email string) { p.senderEmail = email }
func (p *Proxy) SetSenderName(name string)   { p.senderName = name }
func (p *Proxy) SetConnType(t string)        { p.connType = t }
func (p *Proxy) SetHandler(h *WebRTCHandler) { p.handler = h }
func (p *Proxy) SetPC(pc *webrtc.PeerConnection) {
	p.pcMu.Lock()
	p.pc = pc
	p.pcMu.Unlock()
}

// logSCTP is a no-op diagnostics hook.
func (p *Proxy) logSCTP() {
}

func (p *Proxy) SetDataDC(dc *webrtc.DataChannel) {
	p.dataMu.Lock()
	p.dataDC = dc
	p.dataMu.Unlock()
	log.Printf("[Proxy] Data channel registered: %s", dc.Label())
}

// getDataDC returns the active open data channel, or fallback if none is open.
func (p *Proxy) getDataDC(fallback *webrtc.DataChannel) *webrtc.DataChannel {
	p.dataMu.RLock()
	ov := p.dataDCOverride
	d := p.dataDC
	p.dataMu.RUnlock()
	if ov != nil && ov.ReadyState() == webrtc.DataChannelStateOpen {
		return ov
	}
	if d != nil && d.ReadyState() == webrtc.DataChannelStateOpen {
		return d
	}
	return fallback
}

func (p *Proxy) SetDataDCAux(idx int, dc *webrtc.DataChannel) {
	if idx < 0 || idx >= numAuxPC {
		return
	}
	p.dataMu.Lock()
	p.auxDC[idx] = dc
	p.dataMu.Unlock()
}

// SetAuxConnType records the connection type of auxiliary channel idx.
func (p *Proxy) SetAuxConnType(idx int, t string) {
	if idx < 0 || idx >= numAuxPC {
		return
	}
	p.dataMu.Lock()
	p.auxConnType[idx] = t
	p.dataMu.Unlock()
}

// getDataDCs returns the open data channels, primary first, then auxiliary.
func (p *Proxy) getDataDCs(fallback *webrtc.DataChannel) []*webrtc.DataChannel {
	p.dataMu.RLock()
	primary := p.dataDCOverride
	if primary == nil || primary.ReadyState() != webrtc.DataChannelStateOpen {
		primary = p.dataDC
	}
	aux := p.auxDC
	p.dataMu.RUnlock()
	out := make([]*webrtc.DataChannel, 0, 1+numAuxPC)
	if primary != nil && primary.ReadyState() == webrtc.DataChannelStateOpen {
		out = append(out, primary)
	} else if fallback != nil {
		out = append(out, fallback)
	}
	for _, d := range aux {
		if d != nil && d.ReadyState() == webrtc.DataChannelStateOpen {
			out = append(out, d)
		}
	}
	return out
}

// RegisterUpgradeDC stores the upgrade data channel without activating it.
func (p *Proxy) RegisterUpgradeDC(dc *webrtc.DataChannel) {
	p.dataMu.Lock()
	p.upgradeDC = dc
	p.dataMu.Unlock()
	log.Printf("[Proxy] Upgrade DC registered (inert until switch): %s", dc.Label())
}

// activateUpgrade switches responses to the upgrade data channel; returns false if it is not open.
func (p *Proxy) activateUpgrade() bool {
	p.dataMu.RLock()
	up := p.upgradeDC
	p.dataMu.RUnlock()
	if up == nil || up.ReadyState() != webrtc.DataChannelStateOpen {
		return false
	}
	p.dataMu.Lock()
	p.dataDCOverride = up
	p.dataMu.Unlock()
	log.Printf("[Proxy] Data-plane → P2P upgrade (%s)", up.Label())
	return true
}

// ActivateUpgradeWhenIdle retries activateUpgrade until it succeeds or times out.
func (p *Proxy) ActivateUpgradeWhenIdle() {
	deadline := time.Now().Add(10 * time.Second)
	for {
		if p.activateUpgrade() {
			return
		}
		if time.Now().After(deadline) {
			log.Printf("[Proxy] upgrade activate timed out (still busy) — staying on relay data")
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// ClearUpgrade reverts responses to the baseline data channel.
func (p *Proxy) ClearUpgrade() {
	p.dataMu.Lock()
	had := p.dataDCOverride != nil || p.upgradeDC != nil
	p.dataDCOverride = nil
	p.upgradeDC = nil
	p.dataMu.Unlock()
	if had {
		log.Printf("[Proxy] Data-plane override cleared → baseline (relay)")
	}
}

const bufHighWater = 2 * 1024 * 1024 // send buffer high-water mark
const bufLowWater = 256 * 1024       // send buffer low-water mark

// installBackpressure installs a shared buffer-drain callback on dc, once.
func (p *Proxy) installBackpressure(dc *webrtc.DataChannel) {
	p.drainMu.Lock()
	if p.drainCh != nil {
		p.drainMu.Unlock()
		return
	}
	p.drainCh = make(chan struct{})
	p.drainMu.Unlock()

	dc.SetBufferedAmountLowThreshold(bufLowWater)
	dc.OnBufferedAmountLow(func() {
		p.drainMu.Lock()
		close(p.drainCh)
		p.drainCh = make(chan struct{})
		p.drainMu.Unlock()
	})
}

const drainStallTimeout = 30 * time.Second // abort a stream whose send buffer stops draining

// waitDrain blocks until dc's send buffer falls below the high-water mark; returns false on stall, cancel or close.
func (p *Proxy) waitDrain(dc *webrtc.DataChannel, ctx context.Context) bool {
	stallStart := time.Now()
	lastBuf := dc.BufferedAmount()
	for dc.BufferedAmount() > bufHighWater {
		if dc.ReadyState() != webrtc.DataChannelStateOpen {
			return false
		}
		if ctx.Err() != nil {
			return false
		}
		curBuf := dc.BufferedAmount()
		if curBuf < lastBuf {
			stallStart = time.Now()
			lastBuf = curBuf
		}
		if time.Since(stallStart) > drainStallTimeout {
			log.Printf("[Proxy] Buffer stall detected (%d KB stuck for %v), aborting stream",
				dc.BufferedAmount()/1024, drainStallTimeout)
			return false
		}
		p.drainMu.Lock()
		ch := p.drainCh
		p.drainMu.Unlock()

		select {
		case <-ch:
			stallStart = time.Now()
			lastBuf = dc.BufferedAmount()
		case <-ctx.Done():
			return false
		case <-time.After(500 * time.Millisecond):
		}
	}
	return true
}

type pendingReq struct {
	method    string
	path      string
	headers   map[string]string
	body      []byte
	createdAt time.Time
	// lastActivityAt is updated when data arrives; used for idle cleanup.
	lastActivityAt time.Time

	// pipeW streams the request body to the local server in pipe mode.
	pipeW *io.PipeWriter
}

type chunkAssembly struct {
	parts     []string
	count     int
	total     int
	createdAt time.Time
}

func NewProxy(baseURL, deviceID string) *Proxy {
	p := &Proxy{
		baseURL:     strings.TrimRight(baseURL, "/"),
		deviceID:    deviceID,
		client:      &http.Client{Timeout: 4 * time.Hour},
		pending:     make(map[string]*pendingReq),
		chunks:      make(map[string]*chunkAssembly),
		bodyBuffer:  make(map[string][]byte),
		cancels:     make(map[string]context.CancelFunc),
		deferredEnd: make(map[string]*webrtc.DataChannel),
		dlStripeReq: make(map[string]int),
	}
	go p.cleanupStaleEntries()
	return p
}

// cleanupStaleEntries periodically removes idle pending requests and orphaned buffers.
func (p *Proxy) cleanupStaleEntries() {
	const idleWindow = 10 * time.Minute
	for {
		time.Sleep(5 * time.Minute)
		now := time.Now()
		p.mu.Lock()
		for id, req := range p.pending {
			last := req.lastActivityAt
			if last.IsZero() {
				last = req.createdAt
			}
			idle := now.Sub(last)
			if idle > idleWindow {
				log.Printf("[Proxy] Cleanup stale pending req=%s (idle=%v, total age=%v)",
					shortID(id), idle, now.Sub(req.createdAt))
				delete(p.pending, id)
			}
		}
		for id, ch := range p.chunks {
			if now.Sub(ch.createdAt) > idleWindow {
				log.Printf("[Proxy] Cleanup stale chunk assembly id=%s (age=%v)", shortID(id), now.Sub(ch.createdAt))
				delete(p.chunks, id)
			}
		}
		for id := range p.bodyBuffer {
			if _, exists := p.pending[id]; !exists {
				log.Printf("[Proxy] Cleanup orphan bodyBuffer id=%s", shortID(id))
				delete(p.bodyBuffer, id)
			}
		}
		staleDeferred := 0
		for id := range p.deferredEnd {
			staleDeferred++
			delete(p.deferredEnd, id)
		}
		if staleDeferred > 0 {
			logv("[Proxy] Cleanup %d orphan deferredEnd entries", staleDeferred)
		}
		p.mu.Unlock()
	}
}

// handleSessionsEndpoint serves /api/system/sessions locally.
func (p *Proxy) handleSessionsEndpoint(dc *webrtc.DataChannel, reqID, method, urlPath string) {
	binDC := p.getDataDC(dc)

	// GET /api/system/sessions/disconnect?id=...
	if strings.HasPrefix(urlPath, "/api/system/sessions/disconnect") {
		sessionID := ""
		if idx := strings.Index(urlPath, "?"); idx >= 0 {
			query := urlPath[idx+1:]
			for _, part := range strings.Split(query, "&") {
				if strings.HasPrefix(part, "id=") {
					sessionID = decodeSessionQueryID(part[3:])
				}
			}
		}
		ok := false
		if sessionID != "" {
			allowed, closed := p.handler.CloseSessionAs(sessionID, p.senderEmail)
			if !allowed {
				p.sendJSONResponse(binDC, reqID, 403, map[string]interface{}{
					"ok": false, "error": "You can't disconnect this session."})
				return
			}
			ok = closed
		}
		resp := map[string]interface{}{"ok": ok}
		status := 200
		if !ok {
			status = 404
			resp["error"] = "session not found"
		}
		p.sendJSONResponse(binDC, reqID, status, resp)
		return
	}

	// GET /api/system/sessions
	all := p.handler.ListSessions()
	sessions := busyListFor(all, p.senderEmail)
	p.sendJSONResponse(binDC, reqID, 200, map[string]interface{}{
		"sessions":     sessions,
		"used":         len(all),
		"max_sessions": maxSessions,
		"current":      p.handler.sessionIDOfProxy(p),
	})
}

// sendJSONResponse sends a complete HTTP-like response back through the DataChannel.
func (p *Proxy) sendJSONResponse(dc *webrtc.DataChannel, reqID string, status int, data interface{}) {
	body, _ := json.Marshal(data)
	proxySendJSON(dc, map[string]interface{}{
		"type":       "http_stream_start",
		"requestId":  reqID,
		"status":     status,
		"statusText": http.StatusText(status),
		"headers":    map[string]string{"Content-Type": "application/json"},
	})
	reqUUID, _ := uuid.Parse(reqID)
	frame := append(reqUUID[:], body...)
	dc.Send(frame)
	proxySendJSON(dc, map[string]interface{}{
		"type":      "http_stream_end",
		"requestId": reqID,
	})
}

// HandleText handles a proxy control message; returns true if it was consumed.
func (p *Proxy) HandleText(dc *webrtc.DataChannel, text string) bool {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		return false
	}

	var msgType string
	if t, ok := raw["type"]; ok {
		json.Unmarshal(t, &msgType)
	}

	switch msgType {
	case "chunk":
		p.assembleChunk(dc, raw)
		return true
	case "http_request_stream_start":
		p.onStreamStart(dc, raw)
		return true
	case "http_request_stream_chunk":
		return true
	case "http_request_stream_end":
		var reqID string
		json.Unmarshal(raw["requestId"], &reqID)
		p.mu.Lock()
		req, hasReq := p.pending[reqID]
		bodyLen := 0
		if hasReq {
			bodyLen = len(req.body)
		}
		hasPipe := hasReq && req.pipeW != nil
		if !hasReq {
			// No stream_start yet: defer until it arrives.
			p.deferredEnd[reqID] = dc
			p.mu.Unlock()
			logv("[Proxy] stream_end DEFERRED (no stream_start yet) req=%s", shortID(reqID))
			return true
		}
		p.mu.Unlock()

		if hasPipe {
			// Pipe mode: closing the writer ends the request body.
			log.Printf("[Proxy] stream_end (pipe) req=%s", shortID(reqID))
			req.pipeW.Close()
		} else {
			// Buffered mode
			log.Printf("[Proxy] stream_end req=%s pending=%v bodyLen=%d", shortID(reqID), hasReq, bodyLen)
			go p.execute(dc, reqID)
		}
		return true
	case "http_cancel_request":
		var reqID string
		json.Unmarshal(raw["requestId"], &reqID)
		p.mu.Lock()
		req, hasReq := p.pending[reqID]
		delete(p.pending, reqID)
		if cancel, ok := p.cancels[reqID]; ok {
			cancel()
			delete(p.cancels, reqID)
			log.Printf("[Proxy] CANCELLED req=%s", shortID(reqID))
		}
		p.mu.Unlock()
		if hasReq && req.pipeW != nil {
			req.pipeW.Close()
		}
		return true
	}

	return strings.HasPrefix(msgType, "http_")
}

// HandleBinary handles a request body frame: [16-byte request UUID][data].
func (p *Proxy) HandleBinary(data []byte) {
	if len(data) < 16 {
		return
	}
	reqUUID, err := uuid.FromBytes(data[:16])
	if err != nil {
		return
	}
	reqID := reqUUID.String()

	p.mu.Lock()
	req, ok := p.pending[reqID]
	if ok && req.pipeW != nil {
		req.lastActivityAt = time.Now()
		pw := req.pipeW
		p.mu.Unlock()
		if _, err := pw.Write(data[16:]); err != nil {
			log.Printf("[Proxy] Pipe write error req=%s: %v", shortID(reqID), err)
		}
		return
	}
	if ok {
		req.lastActivityAt = time.Now()
		req.body = append(req.body, data[16:]...)
	} else {
		// No stream_start yet: buffer the data, up to proxyMaxBuffered.
		buffered := len(p.bodyBuffer[reqID]) + len(data) - 16
		if buffered > proxyMaxBuffered {
			log.Printf("[Proxy] bodyBuffer overflow req=%s (%d > %d) — dropping buffered frames",
				shortID(reqID), buffered, proxyMaxBuffered)
			delete(p.bodyBuffer, reqID)
		} else {
			p.bodyBuffer[reqID] = append(p.bodyBuffer[reqID], data[16:]...)
		}
	}
	p.mu.Unlock()
}

// assembleChunk reassembles a control message split into chunks.
func (p *Proxy) assembleChunk(dc *webrtc.DataChannel, raw map[string]json.RawMessage) {
	var msgID string
	var index, total int
	var data string

	json.Unmarshal(raw["msg_id"], &msgID)
	json.Unmarshal(raw["index"], &index)
	json.Unmarshal(raw["total"], &total)
	json.Unmarshal(raw["data"], &data)

	if msgID == "" || total <= 0 || total > 500 {
		return
	}

	p.mu.Lock()
	buf, ok := p.chunks[msgID]
	if !ok {
		buf = &chunkAssembly{parts: make([]string, total), total: total, createdAt: time.Now()}
		p.chunks[msgID] = buf
	}
	if index >= 0 && index < len(buf.parts) && buf.parts[index] == "" {
		buf.parts[index] = data
		buf.count++
	}
	ready := buf.count == total
	var fullJSON string
	if ready {
		fullJSON = strings.Join(buf.parts, "")
		delete(p.chunks, msgID)
	}
	p.mu.Unlock()

	if ready {
		p.HandleText(dc, fullJSON)
	}
}

// onStreamStart registers a new proxied request.
func (p *Proxy) onStreamStart(dc *webrtc.DataChannel, raw map[string]json.RawMessage) {
	var reqID, method, urlPath string
	json.Unmarshal(raw["requestId"], &reqID)
	json.Unmarshal(raw["method"], &method)
	json.Unmarshal(raw["url"], &urlPath)

	var headers map[string]string
	if h, ok := raw["headers"]; ok {
		json.Unmarshal(h, &headers)
	}
	if headers == nil {
		headers = make(map[string]string)
	}
	if reqID == "" {
		return
	}

	// Record the requested download stripe channel count.
	if dls, ok := raw["dl_stripe"]; ok {
		var ds struct {
			V        int `json:"v"`
			Channels int `json:"channels"`
		}
		if json.Unmarshal(dls, &ds) == nil && ds.Channels >= 2 {
			p.mu.Lock()
			p.dlStripeReq[reqID] = ds.Channels
			p.mu.Unlock()
		}
	}

	prefix := "/" + p.deviceID
	switch {
	case urlPath == prefix:
		urlPath = "/"
	case strings.HasPrefix(urlPath, prefix+"/"):
		urlPath = urlPath[len(prefix):]
	}

	// Session endpoints are handled locally.
	if p.handler != nil && strings.HasPrefix(urlPath, "/api/system/sessions") {
		p.handleSessionsEndpoint(dc, reqID, method, urlPath)
		return
	}

	// Detect streaming upload by X-Stream-Upload header
	isStreamUpload := headers["X-Stream-Upload"] == "true"

	if isStreamUpload {
		// Pipe mode: start the request now and stream the body as it arrives.
		pipeR, pipeW := io.Pipe()
		req := &pendingReq{method: method, path: urlPath, headers: headers, createdAt: time.Now(), lastActivityAt: time.Now(), pipeW: pipeW}

		p.mu.Lock()
		// Prepend data that arrived before stream_start.
		var bodyReader io.Reader = pipeR
		if buffered, ok := p.bodyBuffer[reqID]; ok {
			bodyReader = io.MultiReader(bytes.NewReader(buffered), pipeR)
			log.Printf("[Proxy] Prepending %d buffered bytes for req=%s", len(buffered), shortID(reqID))
			delete(p.bodyBuffer, reqID)
		}
		p.pending[reqID] = req
		// Apply a stream_end that arrived earlier.
		endDC, hasDeferred := p.deferredEnd[reqID]
		if hasDeferred {
			delete(p.deferredEnd, reqID)
		}
		p.mu.Unlock()

		log.Printf("[Proxy] STREAM UPLOAD started req=%s path=%s", shortID(reqID), urlPath)
		go p.executePipe(dc, reqID, req, bodyReader, pipeR)

		if hasDeferred {
			log.Printf("[Proxy] Applying deferred stream_end (pipe) req=%s", shortID(reqID))
			req.pipeW.Close()
			_ = endDC
		}
	} else {
		// Buffered mode
		p.mu.Lock()
		req := &pendingReq{method: method, path: urlPath, headers: headers, createdAt: time.Now(), lastActivityAt: time.Now()}
		if buffered, ok := p.bodyBuffer[reqID]; ok {
			req.body = buffered
			delete(p.bodyBuffer, reqID)
		}
		p.pending[reqID] = req
		// Apply a stream_end that arrived earlier.
		endDC, hasDeferred := p.deferredEnd[reqID]
		if hasDeferred {
			delete(p.deferredEnd, reqID)
		}
		p.mu.Unlock()

		if hasDeferred {
			log.Printf("[Proxy] Applying deferred stream_end req=%s bodyLen=%d", shortID(reqID), len(req.body))
			go p.execute(endDC, reqID)
		}
	}
}

// execute forwards a buffered request to the local server and streams the response back.
func (p *Proxy) execute(dc *webrtc.DataChannel, reqID string) {
	p.mu.Lock()
	req, ok := p.pending[reqID]
	if ok {
		delete(p.pending, reqID)
	}
	p.mu.Unlock()

	if !ok {
		p.sendError(dc, reqID, 400, "Bad Request")
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	p.mu.Lock()
	p.cancels[reqID] = cancel
	p.mu.Unlock()

	defer func() {
		cancel()
		p.mu.Lock()
		delete(p.cancels, reqID)
		p.mu.Unlock()
	}()

	targetURL := p.baseURL + req.path

	var bodyReader io.Reader
	if len(req.body) > 0 {
		bodyReader = strings.NewReader(string(req.body))
	}

	httpReq, err := http.NewRequestWithContext(ctx, req.method, targetURL, bodyReader)
	if err != nil {
		p.sendError(dc, reqID, 500, "Internal Error")
		return
	}

	for k, v := range req.headers {
		if strings.EqualFold(k, "host") {
			continue
		}
		httpReq.Header.Set(k, v)
	}
	authEmail := "unknown"
	if p.senderEmail != "" {
		authEmail = p.senderEmail
	}
	httpReq.Header.Set("X-WebRTC-Auth", authEmail)
	if p.senderName != "" {
		httpReq.Header.Set("X-WebRTC-Name", p.senderName)
	}
	if p.connType != "" {
		httpReq.Header.Set("X-WebRTC-ConnType", p.connType)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			log.Printf("[Proxy] Request cancelled before response req=%s", shortID(reqID))
			return
		}
		p.sendError(dc, reqID, 502, "Bad Gateway")
		return
	}
	defer resp.Body.Close()

	p.streamResponse(dc, reqID, resp, ctx)
}

// executePipe forwards a streaming upload, piping the request body to the local server.
func (p *Proxy) executePipe(dc *webrtc.DataChannel, reqID string, req *pendingReq, body io.Reader, pipeR *io.PipeReader) {
	ctx, cancel := context.WithCancel(context.Background())
	p.mu.Lock()
	p.cancels[reqID] = cancel
	p.mu.Unlock()

	defer func() {
		cancel()
		p.mu.Lock()
		delete(p.cancels, reqID)
		delete(p.pending, reqID)
		p.mu.Unlock()
	}()

	targetURL := p.baseURL + req.path

	httpReq, err := http.NewRequestWithContext(ctx, req.method, targetURL, body)
	if err != nil {
		pipeR.Close()
		p.sendError(dc, reqID, 500, "Internal Error")
		return
	}

	// Unknown length: send the body chunked.
	httpReq.ContentLength = -1

	for k, v := range req.headers {
		if strings.EqualFold(k, "host") || strings.EqualFold(k, "x-stream-upload") {
			continue
		}
		httpReq.Header.Set(k, v)
	}
	authEmail := "unknown"
	if p.senderEmail != "" {
		authEmail = p.senderEmail
	}
	httpReq.Header.Set("X-WebRTC-Auth", authEmail)
	if p.senderName != "" {
		httpReq.Header.Set("X-WebRTC-Name", p.senderName)
	}
	if p.connType != "" {
		httpReq.Header.Set("X-WebRTC-ConnType", p.connType)
	}

	startTime := time.Now()
	resp, err := p.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			log.Printf("[Proxy] Pipe upload cancelled req=%s", shortID(reqID))
			return
		}
		log.Printf("[Proxy] Pipe upload error req=%s: %v", shortID(reqID), err)
		p.sendError(dc, reqID, 502, "Bad Gateway")
		return
	}
	defer resp.Body.Close()

	elapsed := time.Since(startTime).Seconds()
	log.Printf("[Proxy] PIPE UPLOAD DONE %d %s %.1fs req=%s", resp.StatusCode, req.path, elapsed, shortID(reqID))

	p.streamResponse(dc, reqID, resp, ctx)
}

// streamResponse sends the HTTP response back over the data channel.
func (p *Proxy) streamResponse(dc *webrtc.DataChannel, reqID string, resp *http.Response, ctx context.Context) {
	blocked := map[string]bool{
		"x-frame-options": true, "content-security-policy": true,
		"strict-transport-security": true, "transfer-encoding": true,
		"x-content-type-options": true, "referrer-policy": true,
	}
	headers := make(map[string]string)
	for k, vals := range resp.Header {
		if !blocked[strings.ToLower(k)] && len(vals) > 0 {
			headers[k] = vals[0]
		}
	}

	if loc, ok := headers["Location"]; ok {
		loc = strings.NewReplacer(
			"http://127.0.0.1:5000", "",
			"http://localhost:5000", "",
		).Replace(loc)
		if strings.HasPrefix(loc, "/") {
			headers["Location"] = "/remote/" + p.deviceID + loc
		} else {
			headers["Location"] = loc
		}
	}

	binDC := p.getDataDC(dc)
	// Use the striped path when negotiated.
	if p.tryStripedResponse(dc, reqID, resp, ctx, headers) {
		return
	}
	// Start, data and end messages share one channel to keep them in order.
	if err := proxySendJSON(binDC, map[string]interface{}{
		"type":       "http_stream_start",
		"requestId":  reqID,
		"status":     resp.StatusCode,
		"statusText": http.StatusText(resp.StatusCode),
		"headers":    headers,
	}); err != nil {
		return
	}

	// Frame layout: [16-byte request UUID][data].
	reqUUID, _ := uuid.Parse(reqID)
	uuidBytes := reqUUID[:]
	frameBuf := make([]byte, 16+proxyChunkSize)
	copy(frameBuf[:16], uuidBytes)

	readBuf := frameBuf[16:]
	totalBytes := 0
	streamStart := time.Now()
	lastLog := streamStart
	lastLogBytes := 0
	chunks := 0

	// Close the body on cancel to unblock reads.
	cancelDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			resp.Body.Close()
		case <-cancelDone:
		}
	}()
	defer close(cancelDone)

	p.installBackpressure(binDC)

	cancelled := false
	for {
		if ctx.Err() != nil {
			log.Printf("[Proxy] CANCELLED mid-stream req=%s sent=%d MB", shortID(reqID), totalBytes/1024/1024)
			cancelled = true
			break
		}

		n, readErr := io.ReadFull(resp.Body, readBuf)

		if n > 0 {
			if ctx.Err() != nil {
				log.Printf("[Proxy] CANCELLED after read req=%s sent=%d MB", shortID(reqID), totalBytes/1024/1024)
				cancelled = true
				break
			}
			if binDC.ReadyState() != webrtc.DataChannelStateOpen {
				log.Printf("[Proxy] DC closed mid-stream req=%s", shortID(reqID))
				break
			}
			if err := binDC.Send(frameBuf[:16+n]); err != nil {
				log.Printf("[Proxy] Send error: %v req=%s", err, shortID(reqID))
				break
			}
			totalBytes += n
			chunks++

			// Wait while the send buffer is full.
			if binDC.BufferedAmount() > bufHighWater {
				if !p.waitDrain(binDC, ctx) {
					log.Printf("[Proxy] Stream aborted (stall/cancel/DC closed) req=%s sent=%d MB", shortID(reqID), totalBytes/1024/1024)
					break
				}
			}

			// Periodic progress log.
			if now := time.Now(); now.Sub(lastLog) >= 2*time.Second {
				dt := now.Sub(lastLog).Seconds()
				intervalBytes := totalBytes - lastLogBytes
				intervalMBs := float64(intervalBytes) / dt / 1024 / 1024
				buffered := binDC.BufferedAmount()
				log.Printf("[Proxy] PROGRESS %s: sent=%d MB buf=%d KB speed=%.1f MB/s chunks=%d req=%s",
					resp.Request.URL.Path,
					totalBytes/1024/1024,
					buffered/1024,
					intervalMBs,
					chunks,
					shortID(reqID))
				p.logSCTP()
				lastLog = now
				lastLogBytes = totalBytes
			}
		}
		if readErr != nil {
			break
		}
	}

	// Mark the stream incomplete if fewer bytes than Content-Length were sent.
	incomplete := !cancelled && resp.ContentLength >= 0 && int64(totalBytes) < resp.ContentLength

	// No stream_end after a cancel.
	if !cancelled {
		end := map[string]interface{}{
			"type":      "http_stream_end",
			"requestId": reqID,
		}
		if incomplete {
			end["incomplete"] = true
			end["expected"] = resp.ContentLength
			end["sent"] = totalBytes
			log.Printf("[Proxy] INCOMPLETE download req=%s sent=%d expected=%d (truncated upstream, receiver rejects via length-gate)", shortID(reqID), totalBytes, resp.ContentLength)
		}
		if err := proxySendJSON(binDC, end); err != nil {
			log.Printf("[Proxy] WARN: failed to send stream_end req=%s: %v", shortID(reqID), err)
		}
	}

	elapsed := time.Since(streamStart).Seconds()
	speedMBs := 0.0
	if elapsed > 0 {
		speedMBs = float64(totalBytes) / elapsed / 1024 / 1024
	}
	log.Printf("[Proxy] DONE %d %s %d bytes %.1fs %.1f MB/s chunks=%d req=%s",
		resp.StatusCode, resp.Request.URL.Path, totalBytes, elapsed, speedMBs, chunks, shortID(reqID))
}

func (p *Proxy) sendError(dc *webrtc.DataChannel, reqID string, status int, text string) {
	proxySendJSON(dc, map[string]interface{}{
		"type": "http_stream_start", "requestId": reqID,
		"status": status, "statusText": text, "headers": map[string]string{},
	})
	proxySendJSON(dc, map[string]interface{}{
		"type": "http_stream_end", "requestId": reqID,
	})
}

func proxySendJSON(dc *webrtc.DataChannel, v interface{}) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return dc.SendText(string(data))
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
