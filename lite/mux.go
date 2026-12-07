package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// runMux 下载「音视频分离」的两条流，再用 ffmpeg 无损合并成 MP4。
// B 站、部分自建站点的 DASH 只给分离流，必须合并才能正常播放。
func (a *app) runMux(ctx context.Context, t *Task, req downloadReq) error {
	if req.AudioURL == "" {
		return errors.New("这条流缺少音频地址，不能合并")
	}
	if !a.ffmpegAvailable() {
		return errors.New("合并音视频需要 ffmpeg（构建时设 WITH_FFMPEG=1）")
	}

	dir, err := a.downloadDir(req.Subdir)
	if err != nil {
		return err
	}
	base := req.Name
	if base == "" {
		base = "mux-" + t.ID
	}
	base = strings.TrimSuffix(sanitizeName(base), filepath.Ext(sanitizeName(base)))
	if base == "" {
		base = "mux-" + t.ID
	}
	t.setName(base + ".mp4")

	tmpDir := filepath.Join(a.dataDir, "tmp", t.ID)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	vPath := filepath.Join(tmpDir, "video.m4s")
	aPath := filepath.Join(tmpDir, "audio.m4s")

	opts := reqOpts{Cookie: req.Cookie, UA: req.UA}
	ref := req.Referer
	if ref == "" {
		ref = biliDirectReferer(req.URL)
	}
	opts.Referer = ref

	if _, err := a.fetchToFile(ctx, t, req.URL, vPath, opts); err != nil {
		return fmt.Errorf("视频流下载失败：%v", err)
	}
	opts.Referer = ref
	if _, err := a.fetchToFile(ctx, t, req.AudioURL, aPath, opts); err != nil {
		return fmt.Errorf("音频流下载失败：%v", err)
	}

	out := filepath.Join(dir, a.uniqueName(dir, base+".mp4"))
	cmd := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-i", vPath, "-i", aPath, "-c", "copy", "-movflags", "+faststart", out)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		_ = os.Remove(out)
		return fmt.Errorf("合并失败：%v %s", err, strings.TrimSpace(stderr.String()))
	}
	t.setPath(out)
	if fi, err := os.Stat(out); err == nil {
		t.setTotal(fi.Size())
		t.mu.Lock()
		t.Done = fi.Size()
		t.mu.Unlock()
	}
	return nil
}

// fetchToFile 流式下载到文件，边写边记进度。
func (a *app) fetchToFile(ctx context.Context, t *Task, rawURL, dst string, opts reqOpts) (int64, error) {
	resp, err := a.fetcher.stream(ctx, rawURL, opts)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	f, err := os.Create(dst)
	if err != nil {
		return 0, err
	}
	if resp.ContentLength > 0 {
		t.mu.Lock()
		t.Total += resp.ContentLength
		t.mu.Unlock()
	}
	n, copyErr := io.Copy(&taskWriter{t: t, w: f}, resp.Body)
	syncErr := f.Sync()
	closeErr := f.Close()
	if copyErr != nil {
		return n, copyErr
	}
	if syncErr != nil {
		return n, syncErr
	}
	if closeErr != nil {
		return n, closeErr
	}
	return n, nil
}
