package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// thumbSem 限制同时抽帧的数量：批量任务完成时不会一下拉起一堆 ffmpeg。
var thumbSem = make(chan struct{}, 2)

// thumbsDir 缩略图缓存目录。
func (a *app) thumbsDir() string {
	dir := filepath.Join(a.dataDir, "thumbs")
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

// makeThumbTo 用 ffmpeg 抽一帧当缩略图；失败就退回第一帧，再失败就算了。
func (a *app) makeThumbTo(ctx context.Context, outPath, mediaPath string) error {
	if !a.ffmpegAvailable() {
		return fmt.Errorf("没有 ffmpeg")
	}
	if fi, err := os.Stat(outPath); err == nil && fi.Size() > 0 {
		return nil
	}
	if _, err := os.Stat(mediaPath); err != nil {
		return err
	}
	attempts := [][]string{
		{"-ss", "3", "-i", mediaPath, "-frames:v", "1", "-vf", "scale=320:-2", "-q:v", "4", outPath},
		{"-i", mediaPath, "-frames:v", "1", "-vf", "scale=320:-2", "-q:v", "4", outPath},
	}
	for _, extra := range attempts {
		args := append([]string{"-hide_banner", "-loglevel", "error", "-y"}, extra...)
		cmd := exec.CommandContext(ctx, "ffmpeg", args...)
		if err := cmd.Run(); err == nil {
			if fi, statErr := os.Stat(outPath); statErr == nil && fi.Size() > 1024 {
				return nil
			}
		}
		_ = os.Remove(outPath)
	}
	return fmt.Errorf("抽帧失败")
}

// thumbForTask 任务级缩略图（任务结束后异步生成）。
func (a *app) thumbForTask(taskID, mediaPath string) {
	thumbSem <- struct{}{}
	defer func() { <-thumbSem }()
	out := filepath.Join(a.thumbsDir(), taskID+".jpg")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := a.makeThumbTo(ctx, out, mediaPath); err != nil {
		_ = os.Remove(out)
	}
}

// handleThumb 任务缩略图：/thumb/<taskID>.jpg
func (a *app) handleThumb(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(r.PathValue("name"))
	if name == "" || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	p := filepath.Join(a.thumbsDir(), name)
	if fi, err := os.Stat(p); err != nil || fi.Size() == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=3600")
	http.ServeFile(w, r, p)
}

// handleFileThumb 文件缩略图：/thumb-file/<文件名>
func (a *app) handleFileThumb(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(r.PathValue("name"))
	if name == "" || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	dir, err := a.downloadDir("")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	src := filepath.Join(dir, name)
	if _, err := os.Stat(src); err != nil {
		http.NotFound(w, r)
		return
	}
	sum := sha256.Sum256([]byte(name))
	out := filepath.Join(a.thumbsDir(), fmt.Sprintf("f-%x.jpg", sum[:8]))
	if fi, err := os.Stat(out); err != nil || fi.Size() == 0 {
		thumbSem <- struct{}{}
		defer func() { <-thumbSem }()
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		if err := a.makeThumbTo(ctx, out, src); err != nil {
			_ = os.Remove(out)
			http.NotFound(w, r)
			return
		}
	}
	w.Header().Set("Cache-Control", "public, max-age=3600")
	http.ServeFile(w, r, out)
}
