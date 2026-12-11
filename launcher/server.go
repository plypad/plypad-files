// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

// HTTP file server for one folder, used by the local UI and the WebRTC tunnel.
package main

import (
	"archive/zip"
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Config directory (device credentials) and plypad.com base URL, set by Configure.
var (
	configDir string
	vpsBase   string
)

// Configure sets the config directory and the plypad.com base URL.
func Configure(cfgDir, vps string) { configDir, vpsBase = cfgDir, vps }

func deviceCreds() (string, string) {
	rd := func(n string) string {
		b, e := os.ReadFile(filepath.Join(configDir, n))
		if e != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	return rd("device.id"), rd("device.key")
}

func validUID(s string) bool {
	if s == "" || len(s) > 80 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

//go:embed web
var webFS embed.FS

// root is the absolute, symlink-resolved folder we serve. Set by ServeOn.
var root string

// fsMu serializes picking a free name and committing it in upload, rename and move.
var fsMu sync.Mutex

var errForbidden = errors.New("forbidden")

// mediaMIME sets Content-Type for media types the stdlib does not detect.
var mediaMIME = map[string]string{
	".mkv": "video/x-matroska", ".mov": "video/quicktime", ".m4v": "video/x-m4v",
	".webm": "video/webm", ".avi": "video/x-msvideo", ".m4a": "audio/mp4",
	".flac": "audio/flac", ".opus": "audio/ogg", ".aac": "audio/aac",
	".heic": "image/heic",
}

// Windows reserved device names (case-insensitive, with or without extension).
var reservedName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[1-9]|lpt[1-9])(\..*)?$`)

// resolveRealpath resolves symlinks on the longest existing prefix of p and
// appends the rest, so it also works for paths that do not exist yet.
func resolveRealpath(p string) string {
	rest := ""
	cur := filepath.Clean(p)
	for {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			if rest == "" {
				return r
			}
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(p)
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// confine resolves a root-relative path to an absolute path inside root.
func confine(rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	rel = strings.ReplaceAll(rel, "\\", "/")
	rel = strings.TrimLeft(rel, "/")
	full := filepath.Join(root, filepath.FromSlash(rel))
	real := resolveRealpath(full)
	if real != root && !strings.HasPrefix(real, root+string(os.PathSeparator)) {
		return "", errForbidden
	}
	return real, nil
}

// validName reports whether name is a valid file name.
func validName(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, `/\:`) {
		return false
	}
	if reservedName.MatchString(name) {
		return false
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return false
	}
	return true
}

// keepBoth never overwrites: if target exists, return a free "name (1).ext".
func keepBoth(target string) string {
	if _, err := os.Lstat(target); err != nil {
		return target
	}
	d := filepath.Dir(target)
	base := filepath.Base(target)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 1; ; i++ {
		cand := filepath.Join(d, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Lstat(cand); err != nil {
			return cand
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// Entries / listing.

type entry struct {
	Name  string  `json:"name"`
	IsDir bool    `json:"is_dir"`
	Size  int64   `json:"size"`
	Mtime float64 `json:"mtime"`
}

func handleList(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	full, err := confine(rel)
	if err != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	fi, err := os.Stat(full)
	if err != nil || !fi.IsDir() {
		http.Error(w, "not found", 404)
		return
	}
	names, err := os.ReadDir(full)
	if err != nil && errors.Is(err, fs.ErrPermission) {
		writeJSON(w, 200, map[string]any{
			"path": rel, "root_name": filepath.Base(root), "entries": []entry{}, "error": noAccessText(),
		})
		return
	}
	out := []entry{}
	for _, de := range names {
		if serviceFile(de.Name()) {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		out = append(out, entry{
			Name: de.Name(), IsDir: de.IsDir(),
			Size: info.Size(), Mtime: float64(info.ModTime().UnixNano()) / 1e9,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	writeJSON(w, 200, map[string]any{
		"path": rel, "root_name": filepath.Base(root), "entries": out,
	})
}

// serviceFile reports whether name is kept in the folder by the app or the operating
// system (upload temps, Finder and Explorer metadata). Such files are left out of
// listings and archives.
func serviceFile(name string) bool {
	if strings.HasPrefix(name, ".plypad-upl-") || strings.HasPrefix(name, "._") {
		return true
	}
	switch strings.ToLower(name) {
	case ".ds_store", "icon\r", ".localized", ".spotlight-v100", ".trashes", ".fseventsd",
		".temporaryitems", ".documentrevisions-v100", ".apdisk", "desktop.ini", "thumbs.db":
		return true
	}
	return false
}

// noAccessText explains an empty listing when the system denies reading the folder.
func noAccessText() string {
	if runtime.GOOS == "darwin" {
		return "macOS is not letting Plypad Files read this folder. On this Mac, allow access in " +
			"System Settings > Privacy & Security > Files and Folders, then reload this page."
	}
	return "Plypad Files has no permission to read this folder."
}

// SSE live folder-watch.

func dirSignature(full string) string {
	des, err := os.ReadDir(full)
	if err != nil {
		return "gone"
	}
	var b strings.Builder
	for _, de := range des {
		if serviceFile(de.Name()) {
			continue // as in handleList
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "%s|%d|%d;", de.Name(), info.ModTime().UnixNano(), info.Size())
	}
	return b.String()
}

func handleEvents(w http.ResponseWriter, r *http.Request) {
	full, err := confine(r.URL.Query().Get("path"))
	if err != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no stream", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	last := "\x00"
	ticker := time.NewTicker(800 * time.Millisecond)
	defer ticker.Stop()
	for {
		cur := dirSignature(full)
		if cur != last {
			last = cur
			fmt.Fprint(w, "data: changed\n\n")
		} else {
			fmt.Fprint(w, "data: ping\n\n")
		}
		fl.Flush()
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}

// Download (single file, Range-aware).

func handleDownload(w http.ResponseWriter, r *http.Request) {
	full, err := confine(r.URL.Query().Get("path"))
	if err != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	fi, err := os.Stat(full)
	if err != nil || fi.IsDir() {
		http.Error(w, "not found", 404)
		return
	}
	f, err := os.Open(full)
	if err != nil {
		http.Error(w, "not found", 404)
		return
	}
	defer f.Close()
	name := filepath.Base(full)
	if mt := mediaMIME[strings.ToLower(filepath.Ext(name))]; mt != "" {
		w.Header().Set("Content-Type", mt)
	}
	if r.URL.Query().Get("dl") == "1" {
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+urlQuote(name))
	}
	// ServeContent adds Accept-Ranges + 206 for Range requests (media seek).
	http.ServeContent(w, r, name, fi.ModTime(), f)
}

// Upload (conflict-safe, atomic temp -> rename).

func handleUpload(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	destDir, err := confine(rel)
	if err != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	if fi, err := os.Stat(destDir); err != nil || !fi.IsDir() {
		http.Error(w, "not found", 404)
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "bad request", 400)
		return
	}
	saved := []string{}
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			http.Error(w, "bad request", 400)
			return
		}
		if part.FormName() != "files" {
			part.Close()
			continue
		}
		name := strings.TrimSpace(filepath.Base(part.FileName()))
		if !validName(name) {
			part.Close()
			continue
		}
		// Stream into a temp file in the same directory, then rename it to a free name.
		tmp, err := os.CreateTemp(destDir, ".plypad-upl-*")
		if err != nil {
			part.Close()
			http.Error(w, "server error", 500)
			return
		}
		_, cErr := io.Copy(tmp, part)
		tmp.Close()
		part.Close()
		if cErr != nil {
			os.Remove(tmp.Name())
			http.Error(w, "upload failed", 500)
			return
		}
		fsMu.Lock()
		final := keepBoth(filepath.Join(destDir, name))
		rErr := os.Rename(tmp.Name(), final)
		fsMu.Unlock()
		if rErr != nil {
			os.Remove(tmp.Name())
			http.Error(w, "server error", 500)
			return
		}
		saved = append(saved, filepath.Base(final))
	}
	writeJSON(w, 200, map[string]any{"saved": saved})
}

// Chunked pipelined upload (init -> parallel chunks -> finish).

func uplTemp(destDir, uid string) (string, bool) {
	if !validUID(uid) {
		return "", false
	}
	return filepath.Join(destDir, ".plypad-upl-"+uid), true
}

func handleUploadInit(w http.ResponseWriter, r *http.Request) {
	destDir, err := confine(r.URL.Query().Get("path"))
	if err != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	if fi, e := os.Stat(destDir); e != nil || !fi.IsDir() {
		http.Error(w, "not found", 404)
		return
	}
	temp, ok := uplTemp(destDir, r.URL.Query().Get("id"))
	if !ok {
		http.Error(w, "bad id", 400)
		return
	}
	// Create an empty temp file; chunks write at their own offsets.
	f, e := os.Create(temp)
	if e != nil {
		http.Error(w, "server error", 500)
		return
	}
	f.Close()
	writeJSON(w, 200, map[string]any{"ok": true})
}

func handleUploadChunk(w http.ResponseWriter, r *http.Request) {
	destDir, err := confine(r.URL.Query().Get("path"))
	if err != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	temp, ok := uplTemp(destDir, r.URL.Query().Get("id"))
	if !ok {
		http.Error(w, "bad id", 400)
		return
	}
	if _, e := os.Stat(temp); e != nil {
		http.Error(w, "conflict", 409)
		return
	}
	off, _ := strconv.ParseInt(r.URL.Query().Get("off"), 10, 64)
	f, e := os.OpenFile(temp, os.O_WRONLY, 0)
	if e != nil {
		http.Error(w, "server error", 500)
		return
	}
	defer f.Close()
	if _, e := f.Seek(off, 0); e != nil {
		http.Error(w, "server error", 500)
		return
	}
	n, cErr := io.Copy(f, r.Body)
	if cErr != nil {
		http.Error(w, "write error", 500)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "n": n}) // client verifies n == chunk size
}

// handleUploadStream writes a streamed request body into the upload temp file
// at the given offset.
func handleUploadStream(w http.ResponseWriter, r *http.Request) {
	destDir, err := confine(r.URL.Query().Get("path"))
	if err != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	temp, ok := uplTemp(destDir, r.URL.Query().Get("id"))
	if !ok {
		http.Error(w, "bad id", 400)
		return
	}
	if _, e := os.Stat(temp); e != nil {
		http.Error(w, "conflict", 409)
		return
	}
	off, _ := strconv.ParseInt(r.URL.Query().Get("off"), 10, 64)
	f, e := os.OpenFile(temp, os.O_WRONLY, 0)
	if e != nil {
		http.Error(w, "server error", 500)
		return
	}
	defer f.Close()
	if _, e := f.Seek(off, 0); e != nil {
		http.Error(w, "server error", 500)
		return
	}
	n, cErr := io.Copy(f, r.Body)
	if cErr != nil {
		http.Error(w, "write error", 500)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "n": n})
}

func handleUploadFinish(w http.ResponseWriter, r *http.Request) {
	destDir, err := confine(r.URL.Query().Get("path"))
	if err != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	temp, ok := uplTemp(destDir, r.URL.Query().Get("id"))
	if !ok {
		http.Error(w, "bad id", 400)
		return
	}
	fi, e := os.Stat(temp)
	if e != nil {
		http.Error(w, "not found", 404)
		return
	}
	name := strings.TrimSpace(filepath.Base(strings.TrimSpace(r.URL.Query().Get("name"))))
	if !validName(name) {
		http.Error(w, "bad name", 400)
		return
	}
	if total, _ := strconv.ParseInt(r.URL.Query().Get("total"), 10, 64); total > 0 && fi.Size() != total {
		writeJSON(w, 409, map[string]any{"error": "incomplete upload"})
		return
	}
	fsMu.Lock()
	final := keepBoth(filepath.Join(destDir, name))
	rErr := os.Rename(temp, final)
	fsMu.Unlock()
	if rErr != nil {
		http.Error(w, "server error", 500)
		return
	}
	writeJSON(w, 200, map[string]any{"saved": filepath.Base(final)})
}

// handleLinkCode requests a pairing code for this device from plypad.com.
func handleLinkCode(w http.ResponseWriter, r *http.Request) {
	did, key := deviceCreds()
	if did == "" || key == "" {
		writeJSON(w, 400, map[string]any{"error": "This PC is not set up yet."})
		return
	}
	vps := vpsBase
	if vps == "" {
		vps = "https://plypad.com"
	}
	body, _ := json.Marshal(map[string]string{"device_id": did, "device_secret": key})
	req, _ := http.NewRequest("POST", vps+"/api/desktop/mint_code", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, e := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if e != nil {
		writeJSON(w, 503, map[string]any{"error": "No connection to plypad.com"})
		return
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		// Return {error, claimed}; 409 means the device is already linked.
		var vps struct {
			Detail  string `json:"detail"`
			Claimed bool   `json:"claimed"`
		}
		_ = json.Unmarshal(b, &vps)
		detail := vps.Detail
		if detail == "" {
			detail = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		if resp.StatusCode == 409 {
			writeJSON(w, 409, map[string]any{"claimed": true, "error": detail})
			return
		}
		writeJSON(w, resp.StatusCode, map[string]any{"error": detail})
		return
	}
	// success: pass the code response through unchanged
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(b)
}

// Mkdir / delete / delete_batch.

func handleMkdir(w http.ResponseWriter, r *http.Request) {
	var body struct{ Path, Name string }
	_ = json.NewDecoder(r.Body).Decode(&body)
	name := strings.TrimSpace(filepath.Base(strings.TrimSpace(body.Name)))
	if !validName(name) {
		http.Error(w, "bad name", 400)
		return
	}
	parent, err := confine(body.Path)
	if err != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	target, err := confine(path.Join(strings.TrimLeft(strings.ReplaceAll(body.Path, "\\", "/"), "/"), name))
	if err != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	_ = parent
	if err := os.MkdirAll(target, 0o755); err != nil {
		http.Error(w, "server error", 500)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func deleteOne(rel string) error {
	full, err := confine(rel)
	if err != nil {
		return err
	}
	if full == root {
		return errors.New("cannot delete the root folder")
	}
	fi, err := os.Lstat(full)
	if err != nil {
		return nil // already gone
	}
	if fi.IsDir() {
		return os.RemoveAll(full)
	}
	return os.Remove(full)
}

func handleDelete(w http.ResponseWriter, r *http.Request) {
	var body struct{ Path string }
	_ = json.NewDecoder(r.Body).Decode(&body)
	if _, err := confine(body.Path); err != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	if err := deleteOne(body.Path); err != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func handleDeleteBatch(w http.ResponseWriter, r *http.Request) {
	var body struct{ Paths []string }
	_ = json.NewDecoder(r.Body).Decode(&body)
	deleted := []string{}
	errs := map[string]string{}
	for _, rel := range body.Paths {
		if err := deleteOne(rel); err != nil {
			errs[rel] = err.Error()
		} else {
			deleted = append(deleted, rel)
		}
	}
	writeJSON(w, 200, map[string]any{"deleted": deleted, "errors": errs})
}

// Rename / move.

func handleRename(w http.ResponseWriter, r *http.Request) {
	var body struct{ Path, Name string }
	_ = json.NewDecoder(r.Body).Decode(&body)
	src, err := confine(body.Path)
	if err != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	if src == root {
		http.Error(w, "forbidden", 403)
		return
	}
	if _, err := os.Lstat(src); err != nil {
		http.Error(w, "not found", 404)
		return
	}
	newName := strings.TrimSpace(filepath.Base(strings.TrimSpace(body.Name)))
	if !validName(newName) {
		http.Error(w, "bad name", 400)
		return
	}
	parentRel := path.Dir(strings.TrimLeft(strings.ReplaceAll(body.Path, "\\", "/"), "/"))
	dest, err := confine(path.Join(parentRel, newName))
	if err != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	fsMu.Lock()
	_, existsErr := os.Lstat(dest)
	if existsErr == nil {
		fsMu.Unlock()
		writeJSON(w, 409, map[string]any{"error": "A file with that name already exists"})
		return
	}
	rErr := os.Rename(src, dest)
	fsMu.Unlock()
	if rErr != nil {
		http.Error(w, "server error", 500)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "name": filepath.Base(dest)})
}

func handleMove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Paths []string
		Dest  string
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	destDir, err := confine(body.Dest)
	if err != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	if fi, err := os.Stat(destDir); err != nil || !fi.IsDir() {
		http.Error(w, "bad dest", 400)
		return
	}
	moved := []string{}
	errs := map[string]string{}
	for _, rel := range body.Paths {
		src, err := confine(rel)
		if err != nil {
			errs[rel] = "forbidden"
			continue
		}
		if src == root {
			errs[rel] = "cannot move the root folder"
			continue
		}
		fi, err := os.Lstat(src)
		if err != nil {
			errs[rel] = "not found"
			continue
		}
		if fi.IsDir() && (destDir == src || strings.HasPrefix(destDir, src+string(os.PathSeparator))) {
			errs[rel] = "cannot move a folder into itself"
			continue
		}
		if filepath.Dir(src) == destDir {
			errs[rel] = "already in this folder"
			continue
		}
		fsMu.Lock()
		target := keepBoth(filepath.Join(destDir, filepath.Base(src)))
		mErr := os.Rename(src, target)
		fsMu.Unlock()
		if mErr != nil {
			errs[rel] = mErr.Error()
			continue
		}
		moved = append(moved, rel)
	}
	writeJSON(w, 200, map[string]any{"moved": moved, "errors": errs})
}

// Download_zip (folder or selection, streamed).

type zipMember struct{ abs, arc string }

// zipMembers expands root-relative paths into archive members inside root.
func zipMembers(rels []string) []zipMember {
	var mem []zipMember
	for _, rel := range rels {
		abs, err := confine(rel)
		if err != nil || abs == root {
			continue
		}
		base := filepath.Base(abs)
		fi, err := os.Stat(abs)
		if err != nil {
			continue
		}
		if fi.IsDir() {
			filepath.WalkDir(abs, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if p != abs && serviceFile(d.Name()) {
					if d.IsDir() {
						return fs.SkipDir
					}
					return nil
				}
				relp, _ := filepath.Rel(abs, p)
				arc := filepath.ToSlash(filepath.Join(base, relp))
				if d.IsDir() {
					mem = append(mem, zipMember{abs: "", arc: arc + "/"}) // keep empty folders
					return nil
				}
				if !d.Type().IsRegular() {
					return nil // regular files only
				}
				real := resolveRealpath(p)
				if real != root && !strings.HasPrefix(real, root+string(os.PathSeparator)) {
					return nil // outside root
				}
				mem = append(mem, zipMember{abs: p, arc: arc})
				return nil
			})
		} else {
			real := resolveRealpath(abs)
			if real == root || strings.HasPrefix(real, root+string(os.PathSeparator)) {
				mem = append(mem, zipMember{abs: abs, arc: base})
			}
		}
	}
	return mem
}

func handleDownloadZip(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	rels := r.Form["path"]
	if len(rels) == 0 {
		rels = r.Form["paths"]
	}
	name := r.FormValue("name")
	if len(rels) == 0 {
		var body struct {
			Paths []string
			Name  string
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		rels = body.Paths
		if name == "" {
			name = body.Name
		}
	}
	if len(rels) == 0 {
		http.Error(w, "bad request", 400)
		return
	}
	members := zipMembers(rels)
	if len(members) == 0 {
		http.Error(w, "not found", 404)
		return
	}
	zipName := "plypad-files.zip"
	if len(rels) == 1 {
		if abs, err := confine(rels[0]); err == nil {
			zipName = filepath.Base(abs) + ".zip"
		}
	} else if name != "" {
		zipName = name + ".zip"
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+urlQuote(zipName))
	w.Header().Set("Cache-Control", "no-store")
	zw := zip.NewWriter(w)
	defer zw.Close()
	for _, m := range members {
		if m.abs == "" {
			_, _ = zw.CreateHeader(&zip.FileHeader{Name: m.arc}) // directory entry (name ends "/")
			continue
		}
		src, err := os.Open(m.abs)
		if err != nil {
			continue // unreadable - skip, keep the archive valid
		}
		fw, err := zw.CreateHeader(&zip.FileHeader{Name: m.arc, Method: zip.Store})
		if err != nil {
			src.Close()
			return
		}
		_, _ = io.Copy(fw, src)
		src.Close()
	}
}

// Static (embedded UI).

func serveEmbedded(w http.ResponseWriter, r *http.Request, name string) {
	b, err := webFS.ReadFile("web/" + name)
	if err != nil {
		http.Error(w, "not found", 404)
		return
	}
	ct := mime.TypeByExtension(filepath.Ext(name))
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	_, _ = w.Write(b)
}

// urlQuote percent-encodes a filename for the RFC 5987 filename* form.
func urlQuote(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0x0f])
		}
	}
	return b.String()
}

// sweepTemps removes leftover .plypad-upl-* upload temp files at startup.
func sweepTemps() {
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".plypad-upl-") {
			os.Remove(p)
		}
		return nil
	})
}

// Age limit and interval for the periodic sweep of stale upload temp files.
const (
	uploadTempTTL   = 2 * time.Hour
	cleanupInterval = 30 * time.Minute
)

// sweepStaleTemps removes .plypad-upl-* temp files older than uploadTempTTL.
func sweepStaleTemps() {
	cutoff := time.Now().Add(-uploadTempTTL)
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.HasPrefix(d.Name(), ".plypad-upl-") {
			return nil
		}
		if info, e := d.Info(); e == nil && info.ModTime().Before(cutoff) {
			os.Remove(p)
		}
		return nil
	})
}

// handleUploadCancel removes the temp file of an aborted upload (best effort).
func handleUploadCancel(w http.ResponseWriter, r *http.Request) {
	destDir, err := confine(r.URL.Query().Get("path"))
	if err == nil {
		if temp, ok := uplTemp(destDir, r.URL.Query().Get("id")); ok {
			os.Remove(temp)
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// localGate accepts only requests with local Host and Origin values.
func localGate(next http.Handler, port string) http.Handler {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("PLYPAD_LOCAL_GATE"))) {
	case "0", "off", "false", "no":
		return next
	}
	allowedHosts := map[string]bool{
		"127.0.0.1:" + port: true,
		"localhost:" + port: true,
		"[::1]:" + port:     true,
	}
	allowedOrigins := map[string]bool{
		"http://127.0.0.1:" + port: true,
		"http://localhost:" + port: true,
		"http://[::1]:" + port:     true,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowedHosts[strings.ToLower(r.Host)] {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if o := strings.ToLower(r.Header.Get("Origin")); o != "" && !allowedOrigins[o] {
			if r.Header.Get("X-WebRTC-Auth") == "" {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// fallbackPorts are tried when the preferred port is busy.
var fallbackPorts = []string{"8778", "8779", "8780"}

// bindPreferring listens on 127.0.0.1 at the preferred port, then the fallback
// ports, then any free port.
func bindPreferring(preferred string) (net.Listener, error) {
	cands := []string{preferred}
	for _, p := range fallbackPorts {
		if p != preferred {
			cands = append(cands, p)
		}
	}
	cands = append(cands, "0")
	var lastErr error
	for _, p := range cands {
		ln, err := net.Listen("tcp", "127.0.0.1:"+p)
		if err == nil {
			return ln, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// portOf returns the port of a bound address.
func portOf(a net.Addr) string {
	if t, ok := a.(*net.TCPAddr); ok {
		return strconv.Itoa(t.Port)
	}
	_, p, err := net.SplitHostPort(a.String())
	if err != nil {
		return ""
	}
	return p
}

// dropWelcome writes welcome.txt into an empty folder.
func dropWelcome(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, de := range entries {
		if !serviceFile(de.Name()) {
			return
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "welcome.txt"), []byte(
		"Thanks for using Plypad Files.\n\n"+
			"This is your Plypad folder. Drop any file here and it shows up in the browser "+
			"instantly, and you can reach it from any device, anywhere, while your PC is on.\n\n"+
			"This is the free version of Plypad, and we're working to make it better all the time.\n"), 0o644)
}

// onboardFlagPath is the file that records a dismissed onboarding banner.
func onboardFlagPath() string { return filepath.Join(configDir, "onboard_dismissed") }

// handleOnboard reports whether the onboarding banner should be shown.
func handleOnboard(w http.ResponseWriter, r *http.Request) {
	// Dismissed earlier.
	if _, err := os.Stat(onboardFlagPath()); err == nil {
		writeJSON(w, 200, map[string]any{"show": false})
		return
	}
	// Hide once the device is linked, and remember it.
	if isDeviceClaimed() {
		_ = os.WriteFile(onboardFlagPath(), []byte("1"), 0o600)
		writeJSON(w, 200, map[string]any{"show": false})
		return
	}
	// Not dismissed and not linked (or plypad.com unreachable).
	writeJSON(w, 200, map[string]any{"show": true})
}

// isDeviceClaimed reports whether this device is linked to an account on
// plypad.com; false on any error.
func isDeviceClaimed() bool {
	did, key := deviceCreds()
	if did == "" || key == "" {
		return false
	}
	vps := vpsBase
	if vps == "" {
		vps = "https://plypad.com"
	}
	body, _ := json.Marshal(map[string]string{"device_id": did, "device_secret": key})
	req, err := http.NewRequest("POST", vps+"/api/desktop/register", bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 6 * time.Second}).Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return false
	}
	var out struct {
		Claimed bool `json:"claimed"`
	}
	if json.NewDecoder(resp.Body).Decode(&out) != nil {
		return false
	}
	return out.Claimed
}

func handleOnboardDismiss(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	_ = os.WriteFile(onboardFlagPath(), []byte("1"), 0o600)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// handleUpdateCheck relays the plypad.com version endpoint to the UI.
func handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	vps := vpsBase
	if vps == "" {
		vps = "https://plypad.com"
	}
	req, err := http.NewRequest("GET", vps+"/api/desktop/version", nil)
	if err != nil {
		writeJSON(w, 503, map[string]any{})
		return
	}
	req.Header.Set("Accept", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		writeJSON(w, 503, map[string]any{})
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	_, _ = w.Write(body)
}

// ServeOn serves folderPath on an already-bound listener and blocks.
func ServeOn(ln net.Listener, folderPath, port string) error {
	abs, err := filepath.Abs(folderPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return err
	}
	root = resolveRealpath(abs)
	dropWelcome(root)
	sweepTemps()
	// Periodically remove stale upload temp files.
	go func() {
		t := time.NewTicker(cleanupInterval)
		defer t.Stop()
		for range t.C {
			sweepStaleTemps()
		}
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			serveEmbedded(w, r, "index.html")
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/static/plypad.png", func(w http.ResponseWriter, r *http.Request) { serveEmbedded(w, r, "plypad.png") })
	// Separate favicon without the logo's transparent rounded corners.
	mux.HandleFunc("/static/favicon.png", func(w http.ResponseWriter, r *http.Request) { serveEmbedded(w, r, "favicon.png") })
	mux.HandleFunc("/static/vendor/", func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/static/vendor/")
		if strings.Contains(p, "..") {
			http.Error(w, "no", 403)
			return
		}
		serveEmbedded(w, r, "vendor/"+p)
	})
	mux.HandleFunc("/api/list", handleList)
	mux.HandleFunc("/api/events", handleEvents)
	mux.HandleFunc("/api/download", handleDownload)
	// Thumbnails for list tiles (thumbs.go).
	mux.HandleFunc("/api/thumb", handleThumb)
	mux.HandleFunc("/api/download_zip", handleDownloadZip)
	mux.HandleFunc("/api/upload", handleUpload)
	mux.HandleFunc("/api/upload_init", handleUploadInit)
	mux.HandleFunc("/api/upload_chunk", handleUploadChunk)
	mux.HandleFunc("/api/upload_stream", handleUploadStream)
	mux.HandleFunc("/api/upload_finish", handleUploadFinish)
	mux.HandleFunc("/api/upload_cancel", handleUploadCancel)
	mux.HandleFunc("/api/link_code", handleLinkCode)
	mux.HandleFunc("/api/update-check", handleUpdateCheck)
	mux.HandleFunc("/api/onboard", handleOnboard)
	mux.HandleFunc("/api/onboard_dismiss", handleOnboardDismiss)
	mux.HandleFunc("/api/mkdir", handleMkdir)
	mux.HandleFunc("/api/delete", handleDelete)
	mux.HandleFunc("/api/delete_batch", handleDeleteBatch)
	mux.HandleFunc("/api/rename", handleRename)
	mux.HandleFunc("/api/move", handleMove)
	registerChatRoutes(mux) // Chat tab routes (chat.go)

	srv := &http.Server{Handler: localGate(mux, port)}
	return srv.Serve(ln)
}
