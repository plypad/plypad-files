// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

const gateInstructions = "You sort messages of a chat. The user has allowed the assistant to work with these folders of their PC:\n%FOLDERS%\n" +
	"Decide whether the assistant has to look into these folders, or create or change a file there, to answer the user's LAST message.\n" +
	"files = true: the message is about the user's files, folders, documents, project, site, page or code kept on the PC; it asks to find, open, read, show, list, check, " +
	"compare, summarise, save, create, edit, fix or restyle something there; it names one of the files or folders listed above; " +
	"or it continues such work from the previous messages (\"and the other one?\", \"now change the title\", \"do it\").\n" +
	"files = false: a greeting or small talk, a question about the assistant itself or what it can do, general knowledge, maths, translation, advice, " +
	"or a request to write text or code that is NOT asked to be saved to a file.\n" +
	"Answer with JSON only."

// gateText is the readable text of one chat message ("" for anything else).
func gateText(raw json.RawMessage) (role, text string) {
	var m struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return "", ""
	}
	s, _ := m.Content.(string)
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 700 {
		s = string(r[:700]) + " ..."
	}
	return m.Role, s
}

// gateTranscript formats the last few turns; ok is false without a final user message.
func gateTranscript(msgs []json.RawMessage) (string, bool) {
	type turn struct{ role, text string }
	var turns []turn
	for _, raw := range msgs {
		if role, text := gateText(raw); (role == "user" || role == "assistant") && text != "" {
			turns = append(turns, turn{role, text})
		}
	}
	if len(turns) == 0 || turns[len(turns)-1].role != "user" {
		return "", false
	}
	if len(turns) > 5 {
		turns = turns[len(turns)-5:]
	}
	var b strings.Builder
	for i, t := range turns {
		switch {
		case i == len(turns)-1:
			b.WriteString("LAST message of the user:\n" + t.text + "\n")
		case t.role == "user":
			b.WriteString("User earlier: " + t.text + "\n")
		default:
			b.WriteString("Assistant earlier: " + t.text + "\n")
		}
	}
	return b.String(), true
}

// needsFiles asks the model whether the last message needs the folders.
func needsFiles(ctx context.Context, cr chatRun) bool {
	talk, ok := gateTranscript(cr.messages)
	if !ok {
		return true
	}
	list := ""
	for _, f := range cr.folders {
		list += "- " + f + folderGlance(f, 40) + "\n"
	}
	req := map[string]any{
		"model":  cr.model,
		"stream": false,
		"messages": []map[string]string{
			{"role": "system", "content": strings.Replace(gateInstructions, "%FOLDERS%", strings.TrimRight(list, "\n"), 1)},
			{"role": "user", "content": talk},
		},
		"format": map[string]any{"type": "object", "properties": map[string]any{"files": map[string]any{"type": "boolean"}}, "required": []string{"files"}},
	}
	opts := map[string]any{}
	for k, v := range cr.options {
		opts[k] = v
	}
	opts["temperature"] = 0
	opts["num_predict"] = 24
	req["options"] = opts
	if hasCap(modelCaps(cr.model), "thinking") {
		req["think"] = false
	}
	body, _ := json.Marshal(req)
	hr, err := http.NewRequestWithContext(ctx, "POST", ollamaBase+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return true
	}
	hr.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Do(hr)
	if err != nil {
		return true
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return true
	}
	var out struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out) != nil {
		return true
	}
	var verdict struct {
		Files *bool `json:"files"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(out.Message.Content)), &verdict) != nil || verdict.Files == nil {
		return true
	}
	return *verdict.Files
}
