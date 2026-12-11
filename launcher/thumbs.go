// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

// Image thumbnails for the file list, cached in the app directory. When no
// thumbnail is available the server responds 204 No Content.
package main

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"image"
	"image/jpeg"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	// Image decoders register themselves on import.
	_ "image/gif"
	_ "image/png"

	"golang.org/x/image/draw"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

const (
	thumbDefaultSize = 96               // default thumbnail box, px
	thumbMaxSize     = 512              // upper limit for the s parameter, px
	thumbQuality     = 75               // JPEG quality
	thumbMaxSource   = 80 << 20         // largest source image to decode
	thumbMaxSVG      = 2 << 20          // largest SVG served as is
	thumbBuildBudget = 15 * time.Second // longest wait for a free worker
	thumbCacheBudget = 200 << 20        // cache directory size limit
)

// thumbDecodable lists the extensions rendered as JPEG thumbnails; SVG is
// served as is, other formats get 204.
var thumbDecodable = map[string]bool{
	"jpg": true, "jpeg": true, "jfif": true,
	"png": true, "gif": true, "bmp": true,
	"webp": true, "tiff": true, "tif": true,
}

// thumbSem limits the number of concurrent thumbnail builds.
var thumbSem = make(chan struct{}, thumbWorkers())

func thumbWorkers() int {
	n := runtime.NumCPU() / 2
	if n < 1 {
		n = 1
	}
	if n > 4 {
		n = 4
	}
	return n
}

func thumbCacheDir() string { return filepath.Join(appDir(), "thumbs") }

var thumbSweepOnce sync.Once

// noThumb responds 204 No Content when no thumbnail is available.
func noThumb(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNoContent)
}

// handleThumb serves a cached or freshly built thumbnail for an image file.
func handleThumb(w http.ResponseWriter, r *http.Request) {
	full, err := confine(r.URL.Query().Get("path"))
	if err != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	fi, err := os.Stat(full)
	if err != nil || fi.IsDir() {
		noThumb(w)
		return
	}

	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(full), "."))

	// SVG is served as is.
	if ext == "svg" {
		if fi.Size() > thumbMaxSVG {
			noThumb(w)
			return
		}
		data, err := os.ReadFile(full)
		if err != nil {
			noThumb(w)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "max-age=3600")
		w.Write(data)
		return
	}

	if !thumbDecodable[ext] || fi.Size() > thumbMaxSource {
		noThumb(w)
		return
	}

	size := thumbDefaultSize
	if s := r.URL.Query().Get("s"); s != "" {
		if v, err := strconv.Atoi(s); err == nil && v > 0 {
			if v > thumbMaxSize {
				v = thumbMaxSize
			}
			size = v
		}
	}

	// The key includes the source mtime and size, so a changed file gets a new key.
	key := thumbKey(full, fi.ModTime().UnixNano(), fi.Size(), size)
	etag := `"` + key + `"`
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	cachePath := filepath.Join(thumbCacheDir(), key+".jpg")
	if data, err := os.ReadFile(cachePath); err == nil && len(data) > 0 {
		// Update mtime; the cache sweep removes least recently used files first.
		now := time.Now()
		_ = os.Chtimes(cachePath, now, now)
		writeThumb(w, data, etag)
		return
	}

	// Wait for a worker slot for at most thumbBuildBudget.
	select {
	case thumbSem <- struct{}{}:
		defer func() { <-thumbSem }()
	case <-time.After(thumbBuildBudget):
		noThumb(w)
		return
	case <-r.Context().Done():
		return
	}

	data, err := buildThumb(full, size)
	if err != nil {
		noThumb(w)
		return
	}

	storeThumb(cachePath, data)
	writeThumb(w, data, etag)
}

func writeThumb(w http.ResponseWriter, data []byte, etag string) {
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "max-age=3600")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Write(data)
}

func thumbKey(path string, mtime, size int64, box int) string {
	h := sha1.New()
	h.Write([]byte(path))
	h.Write([]byte{0})
	h.Write([]byte(strconv.FormatInt(mtime, 10)))
	h.Write([]byte{0})
	h.Write([]byte(strconv.FormatInt(size, 10)))
	h.Write([]byte{0})
	h.Write([]byte(strconv.Itoa(box)))
	return hex.EncodeToString(h.Sum(nil))
}

var errThumbTooLarge = errors.New("image too large")

func buildThumb(path string, box int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	src, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}

	b := src.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 {
		return nil, errThumbTooLarge
	}

	// Fit into a box x box square, keeping the aspect ratio.
	w, h := b.Dx(), b.Dy()
	if w > h {
		h = h * box / w
		w = box
	} else {
		w = w * box / h
		h = box
	}
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}

	// Halve with a fast filter while the image is much larger than the target,
	// then do the final resize with CatmullRom.
	cur, cb := image.Image(src), b
	for cb.Dx()/2 >= w*2 && cb.Dy()/2 >= h*2 {
		half := image.NewRGBA(image.Rect(0, 0, cb.Dx()/2, cb.Dy()/2))
		draw.ApproxBiLinear.Scale(half, half.Bounds(), cur, cb, draw.Src, nil)
		cur, cb = half, half.Bounds()
	}

	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(dst, dst.Bounds(), cur, cb, draw.Src, nil)

	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: thumbQuality}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// storeThumb writes a thumbnail to the cache atomically via a temp file.
func storeThumb(dst string, data []byte) {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return
	}
	tmp.Close()
	if err := os.Rename(name, dst); err != nil {
		os.Remove(name)
		return
	}
	thumbSweepOnce.Do(func() { go sweepThumbCache() })
}

// sweepThumbCache trims the cache to thumbCacheBudget, least recently used
// files first. Runs once per process, after the first write.
func sweepThumbCache() {
	dir := thumbCacheDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type item struct {
		path string
		size int64
		used time.Time
	}
	var items []item
	var total int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		items = append(items, item{filepath.Join(dir, e.Name()), fi.Size(), fi.ModTime()})
		total += fi.Size()
	}
	if total <= thumbCacheBudget {
		return
	}
	sort.Slice(items, func(i, j int) bool { return items[i].used.Before(items[j].used) })
	for _, it := range items {
		if total <= thumbCacheBudget {
			return
		}
		if os.Remove(it.path) == nil {
			total -= it.size
		}
	}
}
