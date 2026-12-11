// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

// Download striping: sends one response across several data channels.

import (
	"context"
	"encoding/binary"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/pion/webrtc/v3"
)

// dlStripeMinBytes is the minimum response size for striping.
const dlStripeMinBytes = 16 * 1024 * 1024

// dlStripeKill reports whether download striping is disabled.
func dlStripeKill() bool {
	return os.Getenv("plypod_dl_striping") == "off"
}

// stripeChan pairs a data channel with its stripe channel id.
type stripeChan struct {
	id int
	dc *webrtc.DataChannel
}

// getStripeChannels returns the open channels usable for striping, primary first.
func (p *Proxy) getStripeChannels() []stripeChan {
	p.dataMu.RLock()
	primary := p.dataDCOverride
	if primary == nil || primary.ReadyState() != webrtc.DataChannelStateOpen {
		primary = p.dataDC
	}
	aux := p.auxDC
	auxCT := p.auxConnType
	p.dataMu.RUnlock()

	out := make([]stripeChan, 0, 1+numAuxPC)
	if primary != nil && primary.ReadyState() == webrtc.DataChannelStateOpen {
		out = append(out, stripeChan{id: 1, dc: primary})
	}
	for i, d := range aux {
		if d != nil && d.ReadyState() == webrtc.DataChannelStateOpen {
			if auxCT[i] == "relay" {
				continue
			}
			out = append(out, stripeChan{id: i + 2, dc: d})
		}
	}
	return out
}

// tryStripedResponse sends the response striped across channels when possible; returns false if it sent nothing.
func (p *Proxy) tryStripedResponse(dc *webrtc.DataChannel, reqID string, resp *http.Response, ctx context.Context, headers map[string]string) bool {
	p.mu.Lock()
	M := p.dlStripeReq[reqID]
	p.mu.Unlock()
	if M < 2 {
		logv("[Proxy] STRIPE-SKIP req=%s reason=advert-M<2 M=%d", reqID, M)
		return false
	}
	if dlStripeKill() {
		logv("[Proxy] STRIPE-SKIP req=%s reason=killswitch", reqID)
		return false
	}
	if resp.ContentLength <= 0 || resp.ContentLength < dlStripeMinBytes {
		logv("[Proxy] STRIPE-SKIP req=%s reason=CL CL=%d min=%d", reqID, resp.ContentLength, dlStripeMinBytes)
		return false
	}
	if p.connType == "relay" {
		logv("[Proxy] STRIPE-SKIP req=%s reason=connType-relay", reqID)
		return false
	}
	chans := p.getStripeChannels()
	if len(chans) < 2 {
		p.dataMu.RLock()
		primOK := (p.dataDCOverride != nil && p.dataDCOverride.ReadyState() == webrtc.DataChannelStateOpen) ||
			(p.dataDC != nil && p.dataDC.ReadyState() == webrtc.DataChannelStateOpen)
		nAux := 0
		for _, d := range p.auxDC {
			if d != nil && d.ReadyState() == webrtc.DataChannelStateOpen {
				nAux++
			}
		}
		auxct := p.auxConnType
		p.dataMu.RUnlock()
		logv("[Proxy] STRIPE-SKIP req=%s reason=chans<2 open=%d primaryOpen=%v auxOpen=%d auxCT=%v connType=%q",
			reqID, len(chans), primOK, nAux, auxct, p.connType)
		return false
	}
	// Use at most the number of channels the browser requested.
	if len(chans) > M {
		chans = chans[:M]
	}
	M = len(chans)

	// Send stream_start on every channel.
	for _, ch := range chans {
		proxySendJSON(ch.dc, map[string]interface{}{
			"type":       "http_stream_start",
			"requestId":  reqID,
			"status":     resp.StatusCode,
			"statusText": http.StatusText(resp.StatusCode),
			"headers":    headers,
			"dl_stripe":  map[string]interface{}{"v": 1, "channels": M},
		})
	}

	// Frame layout: [16-byte request UUID][8-byte offset LE][data].
	reqUUID, _ := uuid.Parse(reqID)
	frame := make([]byte, 24+proxyChunkSize)
	copy(frame[:16], reqUUID[:])
	readBuf := frame[24:]

	for _, ch := range chans {
		p.installBackpressure(ch.dc)
	}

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

	var offset int64
	streamStart := time.Now()
	cancelled := false

	for {
		if ctx.Err() != nil {
			cancelled = true
			break
		}
		n, readErr := io.ReadFull(resp.Body, readBuf)
		if n > 0 {
			if ctx.Err() != nil {
				cancelled = true
				break
			}
			binary.LittleEndian.PutUint64(frame[16:24], uint64(offset))

			// Send on the open channel with the least buffered data.
			var picked *webrtc.DataChannel
			var best uint64
			for _, ch := range chans {
				if ch.dc.ReadyState() != webrtc.DataChannelStateOpen {
					continue
				}
				b := ch.dc.BufferedAmount()
				if picked == nil || b < best {
					picked = ch.dc
					best = b
				}
			}
			if picked == nil {
				log.Printf("[Proxy] Striped: no open channel mid-stream req=%s sent=%d MB", shortID(reqID), offset/1024/1024)
				break
			}
			if err := picked.Send(frame[:24+n]); err != nil {
				log.Printf("[Proxy] Striped send error: %v req=%s", err, shortID(reqID))
				break
			}
			offset += int64(n)

			// Wait while that channel's send buffer is full.
			if picked.BufferedAmount() > bufHighWater {
				if !p.waitDrain(picked, ctx) {
					log.Printf("[Proxy] Striped aborted (stall/cancel/DC closed) req=%s sent=%d MB", shortID(reqID), offset/1024/1024)
					break
				}
			}
		}
		if readErr != nil {
			break
		}
	}

	// Signal end of stream on each channel.
	if ctx.Err() == nil && !cancelled {
		for _, ch := range chans {
			proxySendJSON(ch.dc, map[string]interface{}{
				"type":      "dl_chan_end",
				"requestId": reqID,
				"ch":        ch.id,
			})
		}
	}

	p.mu.Lock()
	delete(p.dlStripeReq, reqID)
	p.mu.Unlock()

	elapsed := time.Since(streamStart).Seconds()
	speedMBs := 0.0
	if elapsed > 0 {
		speedMBs = float64(offset) / elapsed / 1024 / 1024
	}
	log.Printf("[Proxy] STRIPED DONE req=%s sent=%d MB across M=%d ch %.1f MB/s cancelled=%v",
		shortID(reqID), offset/1024/1024, M, speedMBs, cancelled)

	return true
}
