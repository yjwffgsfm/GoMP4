package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
)

// staticAsset 在启动时把内嵌页面读进内存并算好 ETag / gzip，
// 请求路径上只剩一次写，不再反复读 embed.FS、也不重复压缩。
type staticAsset struct {
	ctype string
	body  []byte
	gz    []byte
	etag  string
	cache string
}

var (
	staticOnce sync.Once
	staticMap  map[string]*staticAsset
)

func loadStatic() map[string]*staticAsset {
	staticOnce.Do(func() {
		specs := []struct{ name, ctype, cache string }{
			{"index.html", "text/html; charset=utf-8", "no-cache"},
			{"app.css", "text/css; charset=utf-8", "public, max-age=31536000, immutable"},
			{"app.js", "application/javascript; charset=utf-8", "public, max-age=31536000, immutable"},
		}
		m := make(map[string]*staticAsset, len(specs))
		for _, s := range specs {
			data, err := webFS.ReadFile("web/" + s.name)
			if err != nil {
				continue
			}
			sum := sha256.Sum256(data)
			a := &staticAsset{
				ctype: s.ctype,
				body:  data,
				etag:  `"` + hex.EncodeToString(sum[:8]) + `"`,
				cache: s.cache,
			}
			var gz bytes.Buffer
			zw, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
			if _, err := zw.Write(data); err == nil && zw.Close() == nil && gz.Len() < len(data) {
				a.gz = gz.Bytes()
			}
			m[s.name] = a
		}
		staticMap = m
	})
	return staticMap
}

func (a *app) handleStatic(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		name = "index.html"
	}
	if name == "favicon.ico" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	asset := loadStatic()[name]
	if asset == nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("ETag", asset.etag)
	h.Set("Cache-Control", asset.cache)
	if etagMatch(r.Header.Get("If-None-Match"), asset.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	body := asset.body
	if asset.gz != nil && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		body = asset.gz
		h.Set("Content-Encoding", "gzip")
		h.Set("Vary", "Accept-Encoding")
	}
	h.Set("Content-Type", asset.ctype)
	_, _ = w.Write(body)
}

func etagMatch(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		if strings.TrimSpace(part) == etag {
			return true
		}
	}
	return false
}
