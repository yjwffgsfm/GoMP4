package main

import (
	"compress/gzip"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStaticServeETagAndGzip(t *testing.T) {
	a := newTestApp(t)

	req := httptest.NewRequest("GET", "/app.js", nil)
	w := httptest.NewRecorder()
	a.handleStatic(w, req)
	res := w.Result()
	if res.StatusCode != 200 {
		t.Fatalf("状态=%d", res.StatusCode)
	}
	etag := res.Header.Get("ETag")
	if etag == "" {
		t.Fatal("缺 ETag")
	}
	if !strings.Contains(res.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("静态资源应可长缓存: %q", res.Header.Get("Cache-Control"))
	}
	body, _ := io.ReadAll(res.Body)
	if int64(len(body)) != int64(len(staticMap["app.js"].body)) {
		t.Fatalf("长度=%d", len(body))
	}

	req304 := httptest.NewRequest("GET", "/app.js", nil)
	req304.Header.Set("If-None-Match", etag)
	w304 := httptest.NewRecorder()
	a.handleStatic(w304, req304)
	if w304.Code != 304 {
		t.Fatalf("命中 ETag 应 304，得到 %d", w304.Code)
	}
	if w304.Body.Len() != 0 {
		t.Fatal("304 不该带正文")
	}

	reqGz := httptest.NewRequest("GET", "/app.js", nil)
	reqGz.Header.Set("Accept-Encoding", "gzip")
	wGz := httptest.NewRecorder()
	a.handleStatic(wGz, reqGz)
	if wGz.Header().Get("Content-Encoding") != "gzip" {
		t.Fatal("应返回 gzip")
	}
	zr, err := gzip.NewReader(wGz.Body)
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if len(plain) != len(staticMap["app.js"].body) {
		t.Fatalf("解压后长度=%d", len(plain))
	}
}

func TestStaticIndexNoCache(t *testing.T) {
	a := newTestApp(t)
	w := httptest.NewRecorder()
	a.handleStatic(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 200 {
		t.Fatalf("首页状态=%d", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("首页缓存策略=%q", got)
	}
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("类型=%q", w.Header().Get("Content-Type"))
	}
	// 资源必须带版本号：升级后浏览器不能继续用旧脚本，否则新后端配旧前端会直接“解析失灵”
	body := w.Body.String()
	if !strings.Contains(body, "app.js?v=") || !strings.Contains(body, "app.css?v=") {
		t.Fatal("静态资源缺少版本号")
	}
}

func TestStaticUnknownAndFavicon(t *testing.T) {
	a := newTestApp(t)
	w := httptest.NewRecorder()
	a.handleStatic(w, httptest.NewRequest("GET", "/nope.txt", nil))
	if w.Code != 404 {
		t.Fatalf("未知资源状态=%d", w.Code)
	}
	w2 := httptest.NewRecorder()
	a.handleStatic(w2, httptest.NewRequest("GET", "/favicon.ico", nil))
	if w2.Code != 204 {
		t.Fatalf("favicon 状态=%d", w2.Code)
	}
}
