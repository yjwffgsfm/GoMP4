package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// maxHLSSegments 单个任务的分片上限：正常长视频也就几千片，超过这个数多半是异常清单。
const maxHLSSegments = 20000

type downloadReq struct {
	URL      string `json:"url"`
	Kind     string `json:"kind"`
	Variant  string `json:"variant"`
	Name     string `json:"name"`
	Cookie   string `json:"cookie"`
	Referer  string `json:"referer"`
	UA       string `json:"userAgent"`
	Headers  string `json:"headers"`  // 一行一个 Header
	Proxy    string `json:"proxy"`    // ""=跟随全局，none=不用代理，其它=代理地址
	Subdir   string `json:"subdir"`   // 保存子目录
	Format   string `json:"format"`   // yt-dlp 的 format id
	AudioURL string `json:"audioUrl"` // 音视频分离时的音轨地址
}

func (r downloadReq) opts() reqOpts {
	return reqOpts{
		Cookie:  r.Cookie,
		Referer: r.Referer,
		UA:      r.UA,
		Headers: parseHeaderLines(r.Headers),
		Proxy:   r.Proxy,
	}
}

func (a *app) handleDownload(w http.ResponseWriter, r *http.Request) {
	var req downloadReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	req.URL = strings.TrimSpace(req.URL)
	if req.URL == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 url"))
		return
	}
	req.Cookie = normalizeCookie(req.Cookie)
	if req.Cookie == "" {
		req.Cookie = normalizeCookie(a.settings.Get().DefaultCookie)
	}
	// 没填自定义头时，用这个域名上次成功的那套
	if strings.TrimSpace(req.Headers) == "" {
		req.Headers = a.settings.HeaderRule(hostOf(req.URL))
	}

	kind := req.Kind
	if kind == "" {
		kind = "file"
	}
	switch kind {
	case "hls", "dash", "mux", "ytdlp", "file", "video", "audio":
	default:
		writeErr(w, http.StatusBadRequest, fmt.Errorf("未知类型 %s", kind))
		return
	}

	t := newTask(a.tasks.newID(), req.URL, kind)
	t.ReqName = strings.TrimSpace(req.Name)
	t.Variant = req.Variant
	t.Referer = req.Referer
	t.HeadersRaw = req.Headers
	t.Proxy = req.Proxy
	t.Subdir = req.Subdir
	t.Format = req.Format
	t.AudioURL = req.AudioURL
	a.tasks.add(t)
	a.runTask(t, req)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": t.ID})
}

// runTask 按任务类型启动下载；新建任务与「继续」共用同一套分发。
func (a *app) runTask(t *Task, req downloadReq) {
	switch t.Kind {
	case "hls":
		a.tasks.run(t, func(ctx context.Context) error { return a.runHLS(ctx, t, req) })
	case "dash":
		a.tasks.run(t, func(ctx context.Context) error { return a.runDASH(ctx, t, req) })
	case "mux":
		a.tasks.run(t, func(ctx context.Context) error { return a.runMux(ctx, t, req) })
	case "ytdlp":
		a.tasks.run(t, func(ctx context.Context) error { return a.runYtdlp(ctx, t, req) })
	default:
		a.tasks.run(t, func(ctx context.Context) error { return a.runDirect(ctx, t, req) })
	}
}

// ---- 直链下载（Range 续传）----

func (a *app) runDirect(ctx context.Context, t *Task, req downloadReq) error {
	opts := req.opts()

	name := ""
	if req.Name != "" {
		name = sanitizeName(req.Name)
	}
	if name == "" {
		if _, _, cd, err := a.fetcher.headerInfo(ctx, req.URL, opts); err == nil {
			if n := nameFromDisposition(cd); n != "" {
				name = sanitizeName(n)
			}
		}
	}
	if name == "" {
		name = sanitizeName(nameFromURL(req.URL))
	}
	// 自己填的名字通常不带扩展名，按原地址补一个
	if path.Ext(name) == "" {
		if ext := path.Ext(nameFromURL(req.URL)); ext != "" {
			name += ext
		}
	}

	dir, err := a.downloadDir(req.Subdir)
	if err != nil {
		return err
	}
	part := filepath.Join(dir, name+".part")

	var offset int64
	if fi, err := os.Stat(part); err == nil && fi.Size() > 0 {
		offset = fi.Size()
	}
	t.setName(name)
	// 服务器支持 Range 且文件够大时，用多连接并行拉；否则走下面的单流。
	if offset == 0 {
		if handled, perr := a.directParallel(ctx, t, req, opts, name, dir, part); handled {
			return perr
		}
	}
	hdr := opts
	if offset > 0 {
		hdr.Range = fmt.Sprintf("bytes=%d-", offset)
	}
	resp, err := a.fetcher.stream(ctx, req.URL, hdr)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		_ = os.Remove(part)
		offset = 0
		resp, err = a.fetcher.stream(ctx, req.URL, opts)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("目标返回 HTTP %d", resp.StatusCode)
	}
	// 服务器不认 Range，返回了整份文件：丢掉已下的残片重写，否则内容会重复
	if offset > 0 && resp.StatusCode != http.StatusPartialContent {
		_ = os.Remove(part)
		offset = 0
	}

	total := resp.ContentLength
	if offset > 0 && total > 0 {
		total += offset
	}
	t.setName(name)
	t.setTotal(total)
	// 已下载的部分要算进进度，否则续传完成时会停在 99%
	if offset > 0 {
		t.mu.Lock()
		t.Done = offset
		t.mu.Unlock()
	}

	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("无法写入 %s：%v", part, err)
	}
	pw := &taskWriter{t: t, w: f}
	_, copyErr := io.Copy(pw, resp.Body)
	syncErr := f.Sync()
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}

	final := filepath.Join(dir, a.uniqueName(dir, name))
	if err := os.Rename(part, final); err != nil {
		return err
	}
	t.setPath(final)
	if t.snapshot().Total <= 0 {
		if fi, err := os.Stat(final); err == nil {
			t.setTotal(fi.Size())
		}
	}
	return nil
}

type taskWriter struct {
	t *Task
	w io.Writer
}

func (p *taskWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	if n > 0 {
		p.t.addBytes(int64(n))
	}
	return n, err
}

// ---- HLS 下载 ----

func (a *app) runHLS(ctx context.Context, t *Task, req downloadReq) error {
	opts := req.opts()

	pl, err := a.fetchPlaylist(ctx, req.URL, opts)
	if err != nil {
		return err
	}
	if pl.DRM != "" {
		return errors.New("该流受 DRM 保护，无法下载")
	}
	if pl.Master {
		target := req.Variant
		if target == "" {
			best := pl.bestVariant()
			if best.URL == "" {
				return errors.New("播放列表里没有可用清晰度")
			}
			target = best.URL
		}
		pl, err = a.fetchPlaylist(ctx, target, opts)
		if err != nil {
			return err
		}
		if pl.DRM != "" {
			return errors.New("该流受 DRM 保护，无法下载")
		}
		if pl.Master {
			return errors.New("清晰度地址仍是主播放列表")
		}
	}

	segs := pl.Segments
	if len(segs) == 0 {
		return errors.New("播放列表没有分片")
	}
	if len(segs) > maxHLSSegments {
		return fmt.Errorf("播放列表有 %d 个分片，超过上限 %d", len(segs), maxHLSSegments)
	}
	t.setSegTotal(len(segs))
	if !pl.EndList {
		t.mu.Lock()
		t.Note = "直播流：只抓当前快照"
		t.mu.Unlock()
	}

	tmpDir := filepath.Join(a.dataDir, "tmp", tempKey(req.URL, req.Variant))
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return err
	}
	// 成功才删临时目录（可关）；失败或中断保留，方便续传
	assembled := false
	defer func() {
		if assembled && a.settings.Get().DeleteSegments {
			os.RemoveAll(tmpDir)
		}
	}()

	base := req.Name
	if base == "" {
		base = nameFromURL(req.URL)
	}
	base = sanitizeName(strings.TrimSuffix(strings.TrimSuffix(base, ".m3u8"), ".mp4"))
	if base == "" {
		base = "hls-" + t.ID
	}
	earlyExt := ".ts"
	if pl.isFMP4() || (a.settings.Get().AutoRemux && a.ffmpegAvailable()) {
		earlyExt = ".mp4"
	}
	t.setName(base + earlyExt)

	// 密钥缓存
	var keyMu sync.Mutex
	keyCache := map[string][]byte{}
	getKey := func(k *hlsKey) ([]byte, error) {
		if k == nil || !strings.EqualFold(k.Method, "AES-128") {
			return nil, nil
		}
		keyMu.Lock()
		cached, ok := keyCache[k.URI]
		keyMu.Unlock()
		if ok {
			return cached, nil
		}
		_, data, err := a.fetcher.do(ctx, k.URI, withMax(opts.child(), 1024))
		if err != nil {
			return nil, fmt.Errorf("取密钥失败：%v", err)
		}
		if len(data) != 16 {
			return nil, fmt.Errorf("密钥长度异常（%d 字节）", len(data))
		}
		keyMu.Lock()
		keyCache[k.URI] = data
		keyMu.Unlock()
		return data, nil
	}

	concurrency := a.settings.Get().Concurrency
	if concurrency < 1 {
		concurrency = 1
	}
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error

	fetchOne := func(idx int, seg hlsSeg, dst string) error {
		so := opts.child()
		if seg.Range != nil {
			so.Range = fmt.Sprintf("bytes=%d-%d", seg.Range.Offset, seg.Range.Offset+seg.Range.Length-1)
		}
		resp, err := a.fetcher.stream(ctx, seg.URL, so)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return fmt.Errorf("分片 %d 返回 HTTP %d", idx, resp.StatusCode)
		}

		key, err := getKey(seg.Key)
		if err != nil {
			return err
		}
		f, err := os.Create(dst)
		if err != nil {
			return err
		}
		defer f.Close()

		if key == nil {
			_, err = copyBuffered(&taskWriter{t: t, w: f}, resp.Body)
			return err
		}
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		iv := seg.Key.IV
		if len(iv) != aes.BlockSize {
			iv = make([]byte, aes.BlockSize)
			binary.BigEndian.PutUint64(iv[8:], uint64(seg.Seq))
		}
		plain, err := decryptAES128(raw, key, iv)
		if err != nil {
			return err
		}
		n, err := f.Write(plain)
		if err != nil {
			return err
		}
		t.addBytes(int64(n))
		return nil
	}

	if pl.Init != nil {
		initPath := filepath.Join(tmpDir, "000000-init.bin")
		if fi, statErr := os.Stat(initPath); statErr == nil && fi.Size() > 0 {
			t.addBytes(fi.Size())
		} else if err := fetchOne(-1, *pl.Init, initPath); err != nil {
			return err
		}
	}

	for i, seg := range segs {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, seg hlsSeg) {
			defer wg.Done()
			defer func() { <-sem }()
			dst := filepath.Join(tmpDir, fmt.Sprintf("%08d.bin", i))
			if fi, statErr := os.Stat(dst); statErr == nil && fi.Size() > 0 {
				t.addBytes(fi.Size())
				t.addSeg()
				return
			}
			if err := fetchOne(i, seg, dst); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				return
			}
			t.addSeg()
		}(i, seg)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if firstErr != nil {
		return firstErr
	}

	dir, err := a.downloadDir(req.Subdir)
	if err != nil {
		return err
	}
	ext := ".ts"
	if pl.isFMP4() {
		ext = ".mp4"
	}
	final := filepath.Join(dir, a.uniqueName(dir, base+ext))
	out, err := os.Create(final)
	if err != nil {
		return fmt.Errorf("无法写入 %s：%v", final, err)
	}

	writeFile := func(p string) error {
		src, err := os.Open(p)
		if err != nil {
			return err
		}
		defer src.Close()
		_, err = io.Copy(out, src)
		return err
	}
	if pl.Init != nil {
		if err := writeFile(filepath.Join(tmpDir, "000000-init.bin")); err != nil {
			out.Close()
			return err
		}
	}
	for i := range segs {
		if err := writeFile(filepath.Join(tmpDir, fmt.Sprintf("%08d.bin", i))); err != nil {
			out.Close()
			return err
		}
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	assembled = true

	t.setName(filepath.Base(final))
	t.setPath(final)
	if fi, err := os.Stat(final); err == nil {
		t.setTotal(fi.Size())
		t.mu.Lock()
		t.Done = fi.Size()
		t.mu.Unlock()
	}

	switch {
	case ext != ".ts":
		// fMP4 拼接后本身就是 MP4
	case !a.settings.Get().AutoRemux:
		if a.ffmpegAvailable() {
			t.mu.Lock()
			t.Note = "按设置在文件列表里点「转 MP4」即可"
			t.mu.Unlock()
		}
	case !a.ffmpegAvailable():
		t.mu.Lock()
		t.Note = "镜像里没有 ffmpeg，保留 .ts（重建时设 WITH_FFMPEG=1 可自动转 MP4）"
		t.mu.Unlock()
	default:
		mp4 := strings.TrimSuffix(final, ".ts") + ".mp4"
		if err := a.remuxToMP4(ctx, final, mp4); err != nil {
			t.mu.Lock()
			t.Note = "转 MP4 失败，保留 .ts：" + err.Error()
			t.mu.Unlock()
			return nil
		}
		_ = os.Remove(final)
		t.setName(filepath.Base(mp4))
		t.setPath(mp4)
		if fi, err := os.Stat(mp4); err == nil {
			t.setTotal(fi.Size())
			t.mu.Lock()
			t.Done = fi.Size()
			t.mu.Unlock()
		}
	}
	return nil
}

func decryptAES128(data, key, iv []byte) ([]byte, error) {
	if len(data) == 0 {
		return data, nil
	}
	if len(data)%aes.BlockSize != 0 {
		data = data[:len(data)-len(data)%aes.BlockSize]
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	cbc := cipher.NewCBCDecrypter(block, iv)
	out := make([]byte, len(data))
	cbc.CryptBlocks(out, data)
	if n := len(out); n > 0 {
		pad := int(out[n-1])
		if pad > 0 && pad <= aes.BlockSize && pad <= n {
			valid := true
			for i := n - pad; i < n; i++ {
				if int(out[i]) != pad {
					valid = false
					break
				}
			}
			if valid {
				out = out[:n-pad]
			}
		}
	}
	return out, nil
}

func (a *app) fetchPlaylist(ctx context.Context, rawURL string, opts reqOpts) (*hlsPlaylist, error) {
	resp, body, err := a.fetcher.do(ctx, rawURL, withMax(opts.child(), 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("播放列表返回 HTTP %d", resp.StatusCode)
	}
	return parseM3U8(body, rawURL)
}

// ---- DASH ----

func (a *app) runDASH(ctx context.Context, t *Task, req downloadReq) error {
	if !a.ffmpegAvailable() {
		return errors.New("DASH 下载需要容器内安装 ffmpeg（构建时设 WITH_FFMPEG=1）")
	}
	if err := a.checkRemoteTarget(ctx, req.URL); err != nil {
		return err
	}
	dir, err := a.downloadDir(req.Subdir)
	if err != nil {
		return err
	}
	base := req.Name
	if base == "" {
		base = nameFromURL(req.URL)
	}
	base = sanitizeName(strings.TrimSuffix(strings.TrimSuffix(base, ".mpd"), ".mp4"))
	if base == "" {
		base = "dash-" + t.ID
	}
	out := filepath.Join(dir, a.uniqueName(dir, base+".mp4"))
	t.setName(filepath.Base(out))

	args := []string{}
	hdr := ""
	if req.Referer != "" {
		hdr += "Referer: " + req.Referer + "\r\n"
	}
	if req.Cookie != "" {
		hdr += "Cookie: " + req.Cookie + "\r\n"
	}
	// 用户填的附加头（Origin 之类）也要带给 ffmpeg，否则清单会被拒
	for _, line := range strings.Split(req.Headers, "\n") {
		if k, v, ok := splitHeaderLine(line); ok {
			hdr += k + ": " + v + "\r\n"
		}
	}
	if hdr != "" {
		args = append(args, "-headers", hdr)
	}
	if req.UA != "" {
		args = append(args, "-user_agent", req.UA)
	}
	args = append(args, "-i", req.URL, "-c", "copy", out)

	if err := runFFmpeg(ctx, args...); err != nil {
		return fmt.Errorf("ffmpeg 失败：%v", err)
	}
	if err := ctx.Err(); err != nil {
		return err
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

// runFFmpeg 跑一条 ffmpeg 命令；失败时把 stderr 尾部带上，方便定位。
func runFFmpeg(ctx context.Context, args ...string) error {
	full := append([]string{"-hide_banner", "-loglevel", "error", "-y"}, args...)
	cmd := exec.CommandContext(ctx, "ffmpeg", full...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%v %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// tryFFmpegVariants 依次尝试多套参数；输出文件小于 1KB 视为失败。
func tryFFmpegVariants(ctx context.Context, dst string, variants [][]string) error {
	var lastErr error
	for _, args := range variants {
		err := runFFmpeg(ctx, args...)
		if err == nil {
			if fi, statErr := os.Stat(dst); statErr == nil && fi.Size() > 1024 {
				return nil
			}
			lastErr = errors.New("输出文件为空")
			continue
		}
		lastErr = err
		_ = os.Remove(dst)
	}
	return lastErr
}

// remuxToMP4 把 TS 无损封装成 MP4；带 AAC 时先转 ADTS 头，失败则退回更朴素的 copy。
func (a *app) remuxToMP4(ctx context.Context, src, dst string) error {
	return tryFFmpegVariants(ctx, dst, [][]string{
		{"-i", src, "-c", "copy", "-bsf:a", "aac_adtstoasc", "-movflags", "+faststart", dst},
		{"-i", src, "-c", "copy", "-movflags", "+faststart", dst},
		{"-i", src, "-c", "copy", dst},
	})
}

// ffmpegAvailable 只查一次 PATH：进程内 PATH 不会变，健康检查与每个任务都调它。
var ffmpegOnce = sync.OnceValue(func() bool {
	_, err := exec.LookPath("ffmpeg")
	return err == nil
})

func (a *app) ffmpegAvailable() bool { return ffmpegOnce() }

// handleConvert 把下载目录里已有的 .ts 手动转成 .mp4。
func (a *app) handleConvert(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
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
	if !strings.HasSuffix(strings.ToLower(name), ".ts") {
		writeErr(w, http.StatusBadRequest, errors.New("只有 .ts 文件需要转换"))
		return
	}
	dir, err := a.downloadDir("")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	src := filepath.Join(dir, name)
	if _, err := os.Stat(src); err != nil {
		writeErr(w, http.StatusNotFound, errors.New("文件不存在"))
		return
	}
	target := strings.TrimSuffix(name, filepath.Ext(name)) + ".mp4"
	dst := filepath.Join(dir, a.uniqueName(dir, target))

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	if err := a.remuxToMP4(ctx, src, dst); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Errorf("转换失败：%v", err))
		return
	}
	fi, _ := os.Stat(dst)
	var size int64
	if fi != nil {
		size = fi.Size()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": filepath.Base(dst), "size": size})
}

// ---- 公共辅助 ----

func (a *app) downloadDir(subdir string) (string, error) {
	dir := a.dlDir
	sub := strings.Trim(strings.TrimSpace(subdir), "/")
	if sub == "" {
		sub = a.settings.Get().SaveSubdir
	}
	sub = strings.ReplaceAll(sub, "..", "")
	if sub != "" {
		dir = filepath.Join(dir, sub)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("无法创建下载目录：%v", err)
	}
	return dir, nil
}

// uniqueName 遇到重名时追加 (1)(2)…
func (a *app) uniqueName(dir, name string) string {
	stem, ext := splitExt(name)
	candidate := name
	for i := 1; i < 1000; i++ {
		if _, err := os.Stat(filepath.Join(dir, candidate)); os.IsNotExist(err) {
			return candidate
		}
		candidate = fmt.Sprintf("%s (%d)%s", stem, i, ext)
	}
	return fmt.Sprintf("%s-%d%s", stem, time.Now().Unix(), ext)
}
