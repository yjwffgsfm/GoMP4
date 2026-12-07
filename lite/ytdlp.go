package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// yt-dlp 兜底通道：我们自己的解析覆盖不到的站点（YouTube、X、TikTok…）交给它。

func (a *app) ytdlpAvailable() bool {
	_, err := exec.LookPath("yt-dlp")
	return err == nil
}

type ytdlpMeta struct {
	Title    string        `json:"title"`
	Duration float64       `json:"duration"`
	Formats  []ytdlpFormat `json:"formats"`
}

type ytdlpFormat struct {
	FormatID       string  `json:"format_id"`
	Ext            string  `json:"ext"`
	Width          int     `json:"width"`
	Height         int     `json:"height"`
	VCodec         string  `json:"vcodec"`
	ACodec         string  `json:"acodec"`
	Filesize       int64   `json:"filesize"`
	FilesizeApprox int64   `json:"filesize_approx"`
	FormatNote     string  `json:"format_note"`
	Protocol       string  `json:"protocol"`
	FPS            float64 `json:"fps"`
}

// ytdlpArgs 把任务参数翻成 yt-dlp 的命令行。
func ytdlpArgs(opts reqOpts) []string {
	args := []string{}
	if opts.Proxy != "" {
		if strings.EqualFold(opts.Proxy, "none") || strings.EqualFold(opts.Proxy, "direct") {
			args = append(args, "--proxy", "")
		} else {
			args = append(args, "--proxy", opts.Proxy)
		}
	}
	if opts.Referer != "" {
		args = append(args, "--referer", opts.Referer)
	}
	if opts.UA != "" {
		args = append(args, "--user-agent", opts.UA)
	}
	if opts.Cookie != "" {
		args = append(args, "--add-header", "Cookie: "+opts.Cookie)
	}
	for k, v := range opts.Headers {
		args = append(args, "--add-header", k+": "+v)
	}
	return args
}

// probeYtdlp 用 yt-dlp -J 拿格式列表。
func (a *app) probeYtdlp(ctx context.Context, rawURL string, opts reqOpts) (*pageInfo, []Item, error) {
	if !a.ytdlpAvailable() {
		return nil, nil, fmt.Errorf("镜像里没有 yt-dlp（重建时启用 WITH_YTDLP=1）")
	}
	if err := a.checkRemoteTarget(ctx, rawURL); err != nil {
		return nil, nil, err
	}
	args := append(ytdlpArgs(opts), "--no-playlist", "--no-warnings", "-J", rawURL)
	cmd := exec.CommandContext(ctx, "yt-dlp", args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, nil, fmt.Errorf("yt-dlp 解析失败：%s", firstLines(msg, 3))
	}
	var meta ytdlpMeta
	if err := json.Unmarshal(out, &meta); err != nil {
		return nil, nil, fmt.Errorf("yt-dlp 返回内容无法解析")
	}
	page := &pageInfo{URL: rawURL, Title: strings.TrimSpace(meta.Title)}
	if page.Title == "" {
		page.Title = rawURL
	}
	items := []Item{}
	for _, f := range meta.Formats {
		if f.FormatID == "" || f.Ext == "" {
			continue
		}
		if f.VCodec == "none" && f.ACodec == "none" {
			continue
		}
		size := f.Filesize
		if size == 0 {
			size = f.FilesizeApprox
		}
		kind := "video"
		if f.VCodec == "none" {
			kind = "audio"
		}
		note := []string{}
		if f.FormatNote != "" {
			note = append(note, f.FormatNote)
		}
		if f.VCodec != "" && f.VCodec != "none" {
			note = append(note, f.VCodec)
		}
		if f.ACodec != "" && f.ACodec != "none" {
			note = append(note, "含音频")
		} else if kind == "video" {
			note = append(note, "纯视频")
		}
		items = append(items, Item{
			Kind:      kind,
			URL:       rawURL,
			Name:      sanitizeName(page.Title) + "." + f.Ext,
			Size:      size,
			Width:     f.Width,
			Height:    f.Height,
			Note:      strings.Join(note, " · "),
			Source:    "yt-dlp",
			Format:    f.FormatID,
			Referer:   opts.Referer,
			Type:      f.Ext,
			Bandwidth: 0,
		})
	}
	sortItemsBySize(items)
	for i := range items {
		items[i].ID = fmt.Sprintf("y%d", i)
	}
	if len(items) == 0 {
		return page, nil, fmt.Errorf("yt-dlp 没给出可用格式")
	}
	return page, items, nil
}

func sortItemsBySize(items []Item) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j-1].Size < items[j].Size; j-- {
			items[j-1], items[j] = items[j], items[j-1]
		}
	}
}

func firstLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, " / ")
}

var (
	ytdlpProgress = regexp.MustCompile(`\[download\]\s+([\d.]+)%\s+of\s+~?\s*([\d.]+)([KMGT]?)iB`)
	ytdlpFrag     = regexp.MustCompile(`\(frag (\d+)/(\d+)\)`)
)

// runYtdlp 调 yt-dlp 下载，边读输出边更新进度。
func (a *app) runYtdlp(ctx context.Context, t *Task, req downloadReq) error {
	if !a.ytdlpAvailable() {
		return fmt.Errorf("镜像里没有 yt-dlp（重建时启用 WITH_YTDLP=1）")
	}
	if !a.ffmpegAvailable() {
		return fmt.Errorf("yt-dlp 合并音视频需要 ffmpeg")
	}
	if err := a.checkRemoteTarget(ctx, req.URL); err != nil {
		return err
	}
	opts := req.opts()

	dir, err := a.downloadDir(req.Subdir)
	if err != nil {
		return err
	}
	base := req.Name
	if base == "" {
		base = nameFromURL(req.URL)
	}
	base = sanitizeName(strings.TrimSuffix(base, filepath.Ext(base)))
	if base == "" {
		base = "ytdlp-" + t.ID
	}
	t.setName(base + ".mp4")

	format := req.Format
	if format == "" {
		format = "bv*+ba/b"
	}

	args := append(ytdlpArgs(opts),
		"--no-playlist", "--newline", "--no-colors",
		"--merge-output-format", "mp4",
		"-o", filepath.Join(dir, base+".%(ext)s"),
		"-f", format,
		req.URL,
	)
	cmd := exec.CommandContext(ctx, "yt-dlp", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}

	if err := cmd.Start(); err != nil {
		return err
	}
	success := false
	defer func() {
		if !success {
			cleanupPartials(dir, base)
		}
	}()

	var tail []string
	var mu sync.Mutex
	consume := func(sc *bufio.Scanner) {
		for sc.Scan() {
			line := sc.Text()
			if fm := ytdlpFrag.FindStringSubmatch(line); len(fm) == 3 {
				done, _ := strconv.Atoi(fm[1])
				total, _ := strconv.Atoi(fm[2])
				if total > 0 {
					t.setSegTotal(total)
					t.setSegDone(done)
				}
			}
			if m := ytdlpProgress.FindStringSubmatch(line); len(m) == 4 {
				pct, _ := strconv.ParseFloat(m[1], 64)
				val, _ := strconv.ParseFloat(m[2], 64)
				mult := map[string]float64{"": 1, "K": 1024, "M": 1024 * 1024, "G": 1024 * 1024 * 1024, "T": 1024 * 1024 * 1024 * 1024}[m[3]]
				total := int64(val * mult)
				if total > 0 {
					t.setTotal(total)
					t.mu.Lock()
					t.Done = int64(pct / 100 * float64(total))
					t.mu.Unlock()
				}
				continue
			}
			if strings.Contains(line, "ERROR") || strings.Contains(line, "WARNING") || strings.HasPrefix(line, "[") {
				mu.Lock()
				tail = append(tail, line)
				if len(tail) > 8 {
					tail = tail[1:]
				}
				mu.Unlock()
			}
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); consume(bufio.NewScanner(stdout)) }()
	go func() { defer wg.Done(); consume(bufio.NewScanner(stderr)) }()
	wg.Wait()
	if err := cmd.Wait(); err != nil {
		mu.Lock()
		msg := strings.Join(tail, " / ")
		mu.Unlock()
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("yt-dlp 失败：%s", firstLines(msg, 3))
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// 找产物：形如 base.*
	matches, _ := filepath.Glob(filepath.Join(dir, base+".*"))
	var newest string
	var newestSize int64
	for _, p := range matches {
		if strings.HasSuffix(p, ".part") {
			continue
		}
		if fi, err := os.Stat(p); err == nil && fi.Size() > newestSize {
			newest, newestSize = p, fi.Size()
		}
	}
	if newest == "" {
		return fmt.Errorf("yt-dlp 结束但没有找到输出文件")
	}
	success = true
	t.setName(filepath.Base(newest))
	t.setPath(newest)
	t.setTotal(newestSize)
	t.mu.Lock()
	t.Done = newestSize
	t.mu.Unlock()
	return nil
}

// cleanupPartials 取消/失败后清掉 yt-dlp 留下的临时文件。
func cleanupPartials(dir, base string) {
	matches, _ := filepath.Glob(filepath.Join(dir, base+".*"))
	for _, p := range matches {
		switch strings.ToLower(filepath.Ext(p)) {
		case ".part", ".ytdl", ".temp", ".frag", ".tmp":
			_ = os.Remove(p)
		}
	}
}
