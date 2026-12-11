// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

// Cloud chat models over the OpenAI-compatible API.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	cloudPrefix    = "cloud:" // how a cloud model is named in the model picker
	cloudMaxModels = 20
)

func registerChatCloudRoutes(mux *http.ServeMux) {
	chatRoute(mux, "/api/chat/cloud", handleChatCloud)
	chatRoute(mux, "/api/chat/cloud_add", handleCloudAdd)
	chatRoute(mux, "/api/chat/cloud_models", handleCloudModels)
	chatRoute(mux, "/api/chat/cloud_remove", handleCloudRemove)
}

type cloudModel struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	BaseURL  string `json:"base_url"`
	Model    string `json:"model"`
	Key      string `json:"key"` // protected with protectSecret
}

type cloudConfig struct {
	Enabled bool         `json:"enabled"`
	Files   bool         `json:"files"`  // cloud models may use file tools
	Remote  bool         `json:"remote"` // usable over the network
	Models  []cloudModel `json:"models"`
}

func cloudFile() string { return filepath.Join(configDir, "chat_cloud.json") }

func loadCloud() cloudConfig {
	c := cloudConfig{Remote: true}
	if b, err := os.ReadFile(cloudFile()); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	c.Files = c.Files && c.Enabled
	return c
}

func saveCloud(c cloudConfig) error {
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := cloudFile() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, cloudFile())
}

func isCloudRef(name string) bool { return strings.HasPrefix(name, cloudPrefix) }

func (c cloudConfig) find(ref string) (cloudModel, bool) {
	id := strings.TrimPrefix(ref, cloudPrefix)
	for _, m := range c.Models {
		if m.ID == id {
			return m, true
		}
	}
	return cloudModel{}, false
}

func (m cloudModel) label() string { return m.Model + " · " + m.Provider }

var cloudPresets = []map[string]string{
	{"name": "OpenAI", "base_url": "https://api.openai.com/v1"},
	{"name": "OpenRouter", "base_url": "https://openrouter.ai/api/v1"},
	{"name": "DeepSeek", "base_url": "https://api.deepseek.com/v1"},
	{"name": "Z.ai (GLM)", "base_url": "https://api.z.ai/api/paas/v4"},
	{"name": "Groq", "base_url": "https://api.groq.com/openai/v1"},
	{"name": "Mistral", "base_url": "https://api.mistral.ai/v1"},
	{"name": "Together", "base_url": "https://api.together.xyz/v1"},
}

// cloudPublic returns the cloud settings for the page.
func cloudPublic(r *http.Request) map[string]any {
	c := loadCloud()
	models := []map[string]any{}
	for _, m := range c.Models {
		tail := ""
		if k, err := revealSecret(m.Key); err == nil && len(k) > 8 {
			tail = k[len(k)-4:]
		}
		models = append(models, map[string]any{"id": m.ID, "name": cloudPrefix + m.ID, "label": m.label(),
			"provider": m.Provider, "base_url": m.BaseURL, "model": m.Model, "key_tail": tail})
	}
	return map[string]any{"enabled": c.Enabled, "files": c.Files, "remote": c.Remote, "local": !isTunnelRequest(r),
		"models": models, "presets": cloudPresets}
}

const (
	cloudOffMsg    = "Cloud models are switched off on this PC."
	cloudLocalOnly = "Cloud models are set up on the PC itself, not over the network."
)

// GET /api/chat/cloud: settings; POST {enabled, files, remote}: updates them.
func handleChatCloud(w http.ResponseWriter, r *http.Request) {
	if r.Method == "POST" {
		var in struct {
			Enabled bool `json:"enabled"`
			Files   bool `json:"files"`
			Remote  bool `json:"remote"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in) != nil {
			writeJSON(w, 400, map[string]any{"error": "bad request"})
			return
		}
		c := loadCloud()
		if isTunnelRequest(r) {
			if in.Enabled {
				writeJSON(w, 403, map[string]any{"error": "Over the network cloud models can only be switched off. " + cloudLocalOnly})
				return
			}
			c.Enabled = false
		} else {
			c.Enabled, c.Files, c.Remote = in.Enabled, in.Files && in.Enabled, in.Remote
		}
		if err := saveCloud(c); err != nil {
			writeJSON(w, 500, map[string]any{"error": "Could not save the setting."})
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, cloudPublic(r))
}

// cleanBaseURL validates a provider base URL: https, or http for localhost only.
func cleanBaseURL(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("That is not a server address. Example: https://api.openai.com/v1")
	}
	host := strings.ToLower(u.Hostname())
	local := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return "", errors.New("The server address must start with https://")
	}
	return raw, nil
}

func decodeCloudForm(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return false
	}
	if isTunnelRequest(r) {
		writeJSON(w, 403, map[string]any{"error": cloudLocalOnly})
		return false
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(v) != nil {
		writeJSON(w, 400, map[string]any{"error": "bad request"})
		return false
	}
	return true
}

// POST /api/chat/cloud_models {base_url, key}: models offered by the provider.
func handleCloudModels(w http.ResponseWriter, r *http.Request) {
	var in struct {
		BaseURL string `json:"base_url"`
		Key     string `json:"key"`
	}
	if !decodeCloudForm(w, r, &in) {
		return
	}
	base, err := cleanBaseURL(in.BaseURL)
	if err != nil {
		writeJSON(w, 200, map[string]any{"error": err.Error()})
		return
	}
	req, _ := http.NewRequest("GET", base+"/models", nil)
	if k := strings.TrimSpace(in.Key); k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		writeJSON(w, 200, map[string]any{"error": "The server could not be reached."})
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != 200 {
		writeJSON(w, 200, map[string]any{"error": cloudErrorText(resp.StatusCode, body, "")})
		return
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &list)
	ids := []string{}
	for _, m := range list.Data {
		if m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	sort.Strings(ids)
	writeJSON(w, 200, map[string]any{"models": ids})
}

// POST /api/chat/cloud_add {provider, base_url, key, model}: tests and adds a model.
func handleCloudAdd(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Provider string `json:"provider"`
		BaseURL  string `json:"base_url"`
		Key      string `json:"key"`
		Model    string `json:"model"`
	}
	if !decodeCloudForm(w, r, &in) {
		return
	}
	fail := func(msg string) { writeJSON(w, 200, map[string]any{"error": msg}) }
	base, err := cleanBaseURL(in.BaseURL)
	if err != nil {
		fail(err.Error())
		return
	}
	key, model, provider := strings.TrimSpace(in.Key), strings.TrimSpace(in.Model), strings.TrimSpace(in.Provider)
	if model == "" || len(model) > 200 || strings.ContainsAny(model, "\r\n\"") {
		fail("Enter the model name as the provider writes it, for example gpt-4o-mini.")
		return
	}
	if key == "" && !strings.HasPrefix(base, "http://") {
		fail("Enter the API key from your provider account.")
		return
	}
	if len(key) > 500 || strings.ContainsAny(key, " \r\n") {
		fail("That does not look like an API key.")
		return
	}
	if provider == "" {
		if u, err := url.Parse(base); err == nil {
			provider = u.Hostname()
		}
	}
	if len(provider) > 40 {
		provider = provider[:40]
	}
	c := loadCloud()
	if !c.Enabled {
		fail(cloudOffMsg)
		return
	}
	if len(c.Models) >= cloudMaxModels {
		fail(fmt.Sprintf("At most %d cloud models.", cloudMaxModels))
		return
	}
	for _, m := range c.Models {
		if m.BaseURL == base && m.Model == model {
			fail("This model is already added.")
			return
		}
	}
	body, _ := json.Marshal(map[string]any{"model": model, "stream": false,
		"messages": []map[string]string{{"role": "user", "content": "Reply with the single word: ok"}}})
	req, _ := http.NewRequest("POST", base+"/chat/completions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := (&http.Client{Timeout: 90 * time.Second}).Do(req)
	if err != nil {
		fail("The server could not be reached. Check the address and the internet connection.")
		return
	}
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode != 200 {
		fail(cloudErrorText(resp.StatusCode, rb, model))
		return
	}
	protected, err := protectSecret(key)
	if err != nil {
		fail("The key could not be stored safely on this PC, so nothing was saved.")
		return
	}
	c.Models = append(c.Models, cloudModel{ID: randHex(6), Provider: provider, BaseURL: base, Model: model, Key: protected})
	if err := saveCloud(c); err != nil {
		writeJSON(w, 500, map[string]any{"error": "Could not save the setting."})
		return
	}
	writeJSON(w, 200, cloudPublic(r))
}

func handleCloudRemove(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID string `json:"id"`
	}
	if !decodeCloudForm(w, r, &in) {
		return
	}
	c := loadCloud()
	kept := c.Models[:0]
	for _, m := range c.Models {
		if m.ID != in.ID {
			kept = append(kept, m)
		}
	}
	c.Models = kept
	if err := saveCloud(c); err != nil {
		writeJSON(w, 500, map[string]any{"error": "Could not save the setting."})
		return
	}
	writeJSON(w, 200, cloudPublic(r))
}

// cloudErrorText turns a provider error response into a user-facing message.
func cloudErrorText(status int, body []byte, model string) string {
	detail := ""
	var e struct {
		Error  json.RawMessage `json:"error"`
		Detail string          `json:"detail"`
	}
	if json.Unmarshal(body, &e) == nil {
		var obj struct {
			Message string `json:"message"`
		}
		var str string
		switch {
		case json.Unmarshal(e.Error, &obj) == nil && obj.Message != "":
			detail = obj.Message
		case json.Unmarshal(e.Error, &str) == nil && str != "":
			detail = str
		case e.Detail != "":
			detail = e.Detail
		}
	}
	detail = strings.Join(strings.Fields(detail), " ")
	if len(detail) > 220 {
		detail = detail[:220] + "…"
	}
	say := func(s string) string {
		if detail == "" {
			return s
		}
		return s + " The provider says: " + detail
	}
	switch {
	case status == 401 || status == 403:
		return say("The provider did not accept the API key.")
	case status == 404:
		if model != "" {
			return say("The provider has no model called \"" + model + "\", or the server address is wrong.")
		}
		return say("The server address is not right for this provider.")
	case status == 402 || status == 429:
		return say("The provider refused the request: the account is out of credit or over its limit.")
	case status >= 500:
		return say("The provider is having trouble right now (" + strconv.Itoa(status) + "). Try again later.")
	}
	return say("The provider refused the request (" + strconv.Itoa(status) + ").")
}

// toProviderMessages converts Ollama-style messages to the OpenAI format.
func toProviderMessages(msgs []json.RawMessage) []any {
	out := make([]any, 0, len(msgs))
	for _, raw := range msgs {
		var m struct {
			Role    string   `json:"role"`
			Content string   `json:"content"`
			Images  []string `json:"images"`
		}
		if json.Unmarshal(raw, &m) != nil || len(m.Images) == 0 {
			out = append(out, raw)
			continue
		}
		parts := []any{map[string]any{"type": "text", "text": m.Content}}
		for _, img := range m.Images {
			parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:image/jpeg;base64," + img}})
		}
		out = append(out, map[string]any{"role": m.Role, "content": parts})
	}
	return out
}

// runCloud produces one reply from a cloud model, running tool calls between rounds.
func (j *chatJob) runCloud(ctx context.Context, cr chatRun, cm cloudModel, key string) {
	defer j.cancel()
	msgs := toProviderMessages(cr.messages)
	for round := 0; ; round++ {
		req := map[string]any{"model": cm.Model, "messages": msgs, "stream": true}
		if len(cr.tools) > 0 && round < chatToolRounds {
			req["tools"] = cr.tools
		}
		calls, content, ok := j.streamProvider(ctx, cm, key, req)
		if !ok {
			return
		}
		if len(calls) == 0 {
			j.finish("")
			return
		}
		tc := make([]any, 0, len(calls))
		for _, c := range calls {
			args, _ := json.Marshal(c.Function.Arguments)
			tc = append(tc, map[string]any{"id": c.ID, "type": "function", "function": map[string]string{"name": c.Function.Name, "arguments": string(args)}})
		}
		msgs = append(msgs, map[string]any{"role": "assistant", "content": content, "tool_calls": tc})
		for _, c := range calls {
			env := toolEnv{folders: cr.folders, writable: cr.writable, auto: cr.auto, confirm: func(p pendingWrite) bool { return j.askWrite(ctx, p) }}
			out, step := runChatTool(c.Function.Name, c.Function.Arguments, env)
			j.mu.Lock()
			j.steps = append(j.steps, step)
			j.mu.Unlock()
			msgs = append(msgs, map[string]any{"role": "tool", "tool_call_id": c.ID, "content": out})
		}
	}
}

// streamProvider sends one request and streams the SSE reply into the job.
func (j *chatJob) streamProvider(ctx context.Context, cm cloudModel, key string, body map[string]any) (calls []toolCall, content string, ok bool) {
	send := func(withUsage bool) (*http.Response, error) {
		if withUsage {
			body["stream_options"] = map[string]any{"include_usage": true}
		} else {
			delete(body, "stream_options")
		}
		b, _ := json.Marshal(body)
		req, err := http.NewRequestWithContext(ctx, "POST", cm.BaseURL+"/chat/completions", bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		return http.DefaultClient.Do(req)
	}
	resp, err := send(true)
	if err == nil && resp.StatusCode == 400 {
		resp.Body.Close()
		resp, err = send(false)
	}
	if err != nil {
		if ctx.Err() != nil {
			j.finish("")
		} else {
			j.finish("The provider could not be reached. Check the internet connection.")
		}
		return nil, "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		j.finish(cloudErrorText(resp.StatusCode, b, cm.Model))
		return nil, "", false
	}

	type partial struct {
		id, name string
		args     strings.Builder
	}
	var parts []*partial
	var text strings.Builder
	started := time.Now()
	rd := bufio.NewReaderSize(resp.Body, 64<<10)
	for {
		line, err := rd.ReadBytes('\n')
		if data, found := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:")); found {
			data = bytes.TrimSpace(data)
			if !bytes.Equal(data, []byte("[DONE]")) && len(data) > 0 {
				var chunk struct {
					Choices []struct {
						Delta struct {
							Content          string `json:"content"`
							ReasoningContent string `json:"reasoning_content"`
							Reasoning        string `json:"reasoning"`
							ToolCalls        []struct {
								Index    int    `json:"index"`
								ID       string `json:"id"`
								Function struct {
									Name      string `json:"name"`
									Arguments string `json:"arguments"`
								} `json:"function"`
							} `json:"tool_calls"`
						} `json:"delta"`
					} `json:"choices"`
					Usage *struct {
						PromptTokens     int64 `json:"prompt_tokens"`
						CompletionTokens int64 `json:"completion_tokens"`
					} `json:"usage"`
					Error *struct {
						Message string `json:"message"`
					} `json:"error"`
				}
				if json.Unmarshal(data, &chunk) == nil {
					if chunk.Error != nil && chunk.Error.Message != "" {
						j.finish("The provider stopped the reply: " + strings.Join(strings.Fields(chunk.Error.Message), " "))
						return nil, "", false
					}
					j.mu.Lock()
					for _, ch := range chunk.Choices {
						d := ch.Delta
						if think := d.ReasoningContent + d.Reasoning; think != "" {
							if j.thinkStart.IsZero() {
								j.thinkStart = time.Now()
							}
							j.thinking.WriteString(think)
						}
						if d.Content != "" {
							if !j.thinkStart.IsZero() && j.thinkEnd.IsZero() {
								j.thinkEnd = time.Now()
							}
							j.content.WriteString(d.Content)
							text.WriteString(d.Content)
						}
						for _, t := range d.ToolCalls {
							for len(parts) <= t.Index {
								parts = append(parts, &partial{})
							}
							p := parts[t.Index]
							if t.ID != "" {
								p.id = t.ID
							}
							p.name += t.Function.Name
							p.args.WriteString(t.Function.Arguments)
						}
					}
					if chunk.Usage != nil {
						j.evalCount += chunk.Usage.CompletionTokens
						j.promptTokens += chunk.Usage.PromptTokens
					}
					j.mu.Unlock()
				}
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				j.finish("")
				return nil, "", false
			}
			if err != io.EOF {
				j.finish("The connection to the provider was lost.")
				return nil, "", false
			}
			break
		}
	}
	j.mu.Lock()
	j.evalDurNs += time.Since(started).Nanoseconds()
	j.mu.Unlock()
	for i, p := range parts {
		if p.name == "" {
			continue
		}
		var tc toolCall
		tc.ID = p.id
		if tc.ID == "" {
			tc.ID = "call_" + strconv.Itoa(i)
		}
		tc.Function.Name = p.name
		tc.Function.Arguments = map[string]any{}
		if a := strings.TrimSpace(p.args.String()); a != "" {
			if json.Unmarshal([]byte(a), &tc.Function.Arguments) != nil {
				tc.Function.Arguments = map[string]any{}
			}
		}
		calls = append(calls, tc)
	}
	return calls, text.String(), true
}
