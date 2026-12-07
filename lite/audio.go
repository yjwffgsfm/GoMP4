package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// handleExtract 从已有成品里提取音轨（默认 .m4a，能原样 copy 就不重编码）。
func (a *app) handleExtract(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string `json:"name"`
		Format string `json:"format"` // m4a（默认）或 mp3
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if !a.ffmpegAvailable() {
		writeErr(w, http.StatusBadRequest, errors.New("容器里没有 ffmpeg，重建时设 WITH_FFMPEG=1"))
		return
	}
	name := filepath.Base(strings.TrimSpace(req.Name))
	if name == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少文件名"))
		return
	}
	dir, err := a.downloadDir("")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	src := filepath.Join(dir, name)
	if fi, err := os.Stat(src); err != nil || fi.IsDir() {
		writeErr(w, http.StatusNotFound, errors.New("文件不存在"))
		return
	}

	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format != "mp3" {
		format = "m4a"
	}
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	dst := filepath.Join(dir, a.uniqueName(dir, stem+"."+format))

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Minute)
	defer cancel()

	attempts := [][]string{}
	if format == "m4a" {
		attempts = append(attempts,
			[]string{"-i", src, "-vn", "-c:a", "copy", "-movflags", "+faststart", dst},
			[]string{"-i", src, "-vn", "-c:a", "aac", "-b:a", "192k", dst},
		)
	} else {
		attempts = append(attempts,
			[]string{"-i", src, "-vn", "-c:a", "libmp3lame", "-q:a", "2", dst},
			[]string{"-i", src, "-vn", "-c:a", "aac", "-b:a", "192k", "-f", "adts", dst},
		)
	}

	var lastErr error
	for _, extra := range attempts {
		args := append([]string{"-hide_banner", "-loglevel", "error", "-y"}, extra...)
		cmd := exec.CommandContext(ctx, "ffmpeg", args...)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err == nil {
			if fi, statErr := os.Stat(dst); statErr == nil && fi.Size() > 1024 {
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": filepath.Base(dst), "size": fi.Size()})
				return
			}
			lastErr = errors.New("输出文件为空（可能没有音轨）")
			continue
		}
		lastErr = fmt.Errorf("%v %s", err, strings.TrimSpace(stderr.String()))
		_ = os.Remove(dst)
	}
	writeErr(w, http.StatusInternalServerError, fmt.Errorf("提取音频失败：%v", lastErr))
}
