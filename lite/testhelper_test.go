package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// newTestApp 造一个不碰真实网络的 app：目录全在 t.TempDir() 下，内网地址放行。
func newTestApp(t testing.TB) *app {
	t.Helper()
	root := t.TempDir()
	a := &app{
		dlDir:        filepath.Join(root, "download"),
		dataDir:      filepath.Join(root, "data"),
		configDir:    filepath.Join(root, "config"),
		allowPrivate: true,
	}
	for _, d := range []string{a.dlDir, a.dataDir, filepath.Join(a.dataDir, "tmp"), a.configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("建目录 %s: %v", d, err)
		}
	}
	a.settings = newSettingsStore(filepath.Join(a.configDir, "settings.json"), 4, "")
	a.doh = newDoH("0", false)
	a.hosts = newHostsMap(nil)
	a.fetcher = newFetcher(true, false, "", "", a.doh, a.hosts)
	a.bili = &biliAdapter{a: a}
	a.tasks = newTaskManager(a)
	return a
}

// rangeServer 支持 bytes=a-b / bytes=a- 的文件服务器；ignoreRange=true 时永远回整份。
func rangeServer(t testing.TB, body []byte, ignoreRange bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Accept-Ranges", "bytes")
		spec := r.Header.Get("Range")
		if ignoreRange || spec == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = w.Write(body)
			return
		}
		start, end := parseTestRange(spec, len(body))
		if start < 0 {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(body)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(body[start : end+1])
	}))
	t.Cleanup(srv.Close)
	return srv
}

// localHLSHandler 提供一份最小 HLS：/index.m3u8 + /segN.ts。
func localHLSHandler(playlist string, segs [][]byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.m3u8" {
			_, _ = w.Write([]byte(playlist))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/seg") && strings.HasSuffix(r.URL.Path, ".ts") {
			n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/seg"), ".ts"))
			if err == nil && n >= 0 && n < len(segs) {
				_, _ = w.Write(segs[n])
				return
			}
		}
		http.NotFound(w, r)
	}
}

func parseTestRange(spec string, size int) (int, int) {
	spec = strings.TrimPrefix(spec, "bytes=")
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 {
		return -1, -1
	}
	start, err := strconv.Atoi(parts[0])
	if err != nil || start >= size {
		return -1, -1
	}
	end := size - 1
	if parts[1] != "" {
		if v, err := strconv.Atoi(parts[1]); err == nil && v < end {
			end = v
		}
	}
	return start, end
}
