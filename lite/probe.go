package main

import (
	"context"
	"errors"
	"fmt"
	neturl "net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
)

type Variant struct {
	URL       string `json:"url"`
	Bandwidth int    `json:"bandwidth"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	Codecs    string `json:"codecs"`
	Label     string `json:"label"`
}

type Item struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	URL       string    `json:"url"`
	Name      string    `json:"name"`
	Type      string    `json:"type"`
	Size      int64     `json:"size"`
	Width     int       `json:"width"`
	Height    int       `json:"height"`
	Bandwidth int       `json:"bandwidth"`
	Segments  int       `json:"segments"`
	Note      string    `json:"note"`
	DRM       string    `json:"drm"`
	Source    string    `json:"source"`
	AudioURL  string    `json:"audioUrl,omitempty"`
	Format    string    `json:"format,omitempty"`
	Referer   string    `json:"referer,omitempty"`
	Variants  []Variant `json:"variants,omitempty"`
}

type pageInfo struct {
	URL   string `json:"url"`
	Title string `json:"title"`
}

type cand struct {
	URL    string
	Source string
}

var (
	tagSrcRe = regexp.MustCompile(`(?is)<(?:video|audio|source|embed)\b[^>]*?\ssrc\s*=\s*["']([^"']+)["']`)
	iframeRe = regexp.MustCompile(`(?is)<iframe\b[^>]*?\ssrc\s*=\s*["']([^"']+)["']`)
	metaRe   = regexp.MustCompile(`(?is)<meta\b[^>]*>`)
	propRe   = regexp.MustCompile(`(?i)(?:property|name)\s*=\s*["']([^"']+)["']`)
	contRe   = regexp.MustCompile(`(?is)content\s*=\s*["']([^"']*)["']`)
	titleRe  = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
)

func extractTitle(html string) string {
	// 标题在 head 里，先只看前 1MB；极端页面再退回全文，避免为 8MB 正文付正则成本。
	head := html
	if len(head) > 1<<20 {
		head = head[:1<<20]
	}
	if t := titleFrom(head); t != "" {
		return t
	}
	if len(head) != len(html) {
		return titleFrom(html)
	}
	return ""
}

func titleFrom(s string) string {
	if m := titleRe.FindStringSubmatch(s); len(m) == 2 {
		t := strings.TrimSpace(htmlUnescape(m[1]))
		if len([]rune(t)) > 120 {
			t = string([]rune(t)[:120])
		}
		return t
	}
	return ""
}

var htmlReplacer = strings.NewReplacer(
	"&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`,
	"&#39;", "'", "&#x27;", "'", "&nbsp;", " ",
)

func htmlUnescape(s string) string { return htmlReplacer.Replace(s) }

// extractCandidates 从页面里捞出所有可能是媒体的地址。
func extractCandidates(html, baseURL string) []cand {
	out := make([]cand, 0, 32)
	seen := map[string]bool{}

	add := func(raw, source string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		raw = strings.ReplaceAll(raw, `\/`, `/`)
		raw = htmlUnescape(raw)
		low := strings.ToLower(raw)
		for _, bad := range []string{"data:", "blob:", "javascript:", "about:", "mailto:", "magnet:", "ed2k:", "thunder:", "ftp:", "mms:"} {
			if strings.HasPrefix(low, bad) {
				return
			}
		}
		if strings.HasPrefix(raw, "#") {
			return
		}
		// 页面里绝大多数是绝对地址：直接跳过两次 url.Parse。
		abs := raw
		if !isPlainAbsURL(abs) {
			abs = resolveURL(baseURL, raw)
		}
		if abs == "" {
			return
		}
		key := stripFragment(abs)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, cand{URL: abs, Source: source})
	}

	for _, m := range tagSrcRe.FindAllStringSubmatch(html, -1) {
		add(m[1], "页面标签")
	}
	for _, tag := range metaRe.FindAllString(html, -1) {
		pm := propRe.FindStringSubmatch(tag)
		cm := contRe.FindStringSubmatch(tag)
		if len(pm) != 2 || len(cm) != 2 {
			continue
		}
		switch strings.ToLower(pm[1]) {
		case "og:video", "og:video:url", "og:video:secure_url", "og:audio", "og:audio:url", "twitter:player:stream":
			add(cm[1], "meta 声明")
		}
	}
	for _, m := range scanMediaURLs(html) {
		add(m, "页面文本")
	}
	return out
}

var mediaExts = []string{
	"m3u8", "mpd", "mp4", "webm", "mkv", "flv", "mov", "m4v", "m4s", "cmfv", "cmfa",
	"ts", "mp3", "m4a", "aac", "flac", "ogg", "wav", "opus",
}

func urlStopByte(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', '"', '\'', '<', '>', ')', '\\', '`':
		return true
	}
	return false
}

// scanMediaURLs 单遍扫出以 http(s):// 或 // 开头、且带媒体扩展名的地址。
// 比原来的大正则快一个量级，行为覆盖同样的分隔符集合。
func scanMediaURLs(html string) []string {
	out := make([]string, 0, 8)
	for i := 0; i < len(html); i++ {
		c := html[i]
		if c != 'h' && c != '/' {
			continue
		}
		if c == 'h' && !strings.HasPrefix(html[i:], "http://") && !strings.HasPrefix(html[i:], "https://") {
			continue
		}
		if c == '/' && !strings.HasPrefix(html[i:], "//") {
			continue
		}
		j := i
		for j < len(html) && !urlStopByte(html[j]) {
			j++
		}
		if tok := html[i:j]; hasMediaExt(tok) {
			out = append(out, tok)
		}
		i = j
	}
	return out
}

func hasMediaExt(u string) bool {
	for i := 0; i < len(u); i++ {
		if u[i] != '.' {
			continue
		}
		rest := u[i+1:]
		for _, ext := range mediaExts {
			if len(rest) < len(ext) || !strings.EqualFold(rest[:len(ext)], ext) {
				continue
			}
			if len(rest) == len(ext) || !isAlnumByte(rest[len(ext)]) {
				return true
			}
		}
	}
	return false
}

func isAlnumByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func extractIframes(html, baseURL string, limit int) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, m := range iframeRe.FindAllStringSubmatch(html, -1) {
		u := resolveURL(baseURL, m[1])
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, u)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func classifyKind(rawURL, ctype string) string {
	ct := strings.ToLower(ctype)
	ext := lowerExt(rawURL)
	switch {
	case strings.Contains(ct, "mpegurl") || strings.Contains(ct, "m3u8") || ext == "m3u8":
		return "hls"
	case strings.Contains(ct, "dash+xml") || ext == "mpd":
		return "dash"
	case strings.HasPrefix(ct, "video/") || ext == "mp4" || ext == "webm" || ext == "mkv" ||
		ext == "flv" || ext == "mov" || ext == "m4v" || ext == "ts" ||
		ext == "m4s" || ext == "cmfv" || ext == "cmfa":
		return "video"
	case strings.HasPrefix(ct, "audio/") || ext == "mp3" || ext == "m4a" || ext == "aac" ||
		ext == "flac" || ext == "ogg" || ext == "wav" || ext == "opus":
		return "audio"
	case strings.Contains(ct, "json") || strings.Contains(ct, "text/plain"):
		return "other"
	}
	return "other"
}

func kindRank(k string) int {
	switch k {
	case "hls":
		return 0
	case "dash":
		return 1
	case "video":
		return 2
	case "audio":
		return 3
	default:
		return 4
	}
}

// probe 分析一个页面（或直接一个媒体地址）。
func (a *app) probe(ctx context.Context, rawURL string, opts reqOpts, deep bool) (*pageInfo, []Item, error) {
	if page, items, handled, err := a.probeSite(ctx, rawURL, opts, deep); handled {
		if err != nil {
			return nil, nil, err
		}
		return page, items, nil
	}
	if opts.Referer == "" {
		opts.Referer = biliDirectReferer(rawURL)
	}
	page := &pageInfo{URL: rawURL}
	resp, body, err := a.fetcher.do(ctx, rawURL, withMax(opts.child(), 8<<20))
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode >= 400 {
		msg := fmt.Sprintf("目标返回 HTTP %d", resp.StatusCode)
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			if opts.Referer == "" {
				msg += "（站点可能在验 Referer：在「高级选项」里填上来源页地址再试）"
			} else {
				msg += "（Referer 已带 " + opts.Referer + "，可能还需要 Cookie）"
			}
		}
		return nil, nil, errors.New(msg)
	}
	finalURL := rawURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	page.URL = finalURL
	ctype := resp.Header.Get("Content-Type")

	switch classifyKind(finalURL, ctype) {
	case "hls":
		it := a.inspectManifest(ctx, "hls", finalURL, ctype, opts)
		it.ID = "i0"
		if it.Referer == "" {
			it.Referer = opts.Referer
		}
		return page, []Item{it}, nil
	case "dash":
		it := a.inspectManifest(ctx, "dash", finalURL, ctype, opts)
		it.ID = "i0"
		if it.Referer == "" {
			it.Referer = opts.Referer
		}
		return page, []Item{it}, nil
	case "video", "audio":
		kind := classifyKind(finalURL, ctype)
		size, ct, _, _ := a.fetcher.headerInfo(ctx, finalURL, opts)
		ref := biliDirectReferer(finalURL)
		if ref == "" {
			ref = opts.Referer
		}
		return page, []Item{{
			ID: "i0", Kind: kind, URL: finalURL, Name: nameFromURL(finalURL),
			Type: ct, Size: size, Source: "直链", Referer: ref,
		}}, nil
	}

	html := string(body)
	page.Title = extractTitle(html)
	if unpacked := unpackPacker(html); unpacked != "" {
		html += "\n" + unpacked
	}
	// 页面里抓到的 CDN 地址一般需要 Referer，默认用页面地址兜底
	if opts.Referer == "" {
		opts.Referer = finalURL
	}
	cands := extractCandidates(html, finalURL)

	if deep {
		iframes := extractIframes(html, finalURL, 5)
		var mu sync.Mutex
		var wg sync.WaitGroup
		for _, ifr := range iframes {
			wg.Add(1)
			go func(ifr string) {
				defer wg.Done()
				ifrOpts := opts.child()
				ifrOpts.Referer = finalURL
				_, ifrBody, err := a.fetcher.do(ctx, ifr, withMax(ifrOpts, 4<<20))
				if err != nil {
					return
				}
				extra := extractCandidates(string(ifrBody), ifr)
				for i := range extra {
					extra[i].Source = "内嵌页"
				}
				mu.Lock()
				cands = append(cands, extra...)
				mu.Unlock()
			}(ifr)
		}
		wg.Wait()
	}
	if len(cands) > 80 {
		cands = cands[:80]
	}
	items := a.inspectCandidates(ctx, cands, opts)
	// 页面解析出来的地址，下载时也要同一个 Referer，否则 CDN 403
	for i := range items {
		if items[i].Referer == "" {
			items[i].Referer = opts.Referer
		}
	}
	// 用页面标题当成品名，免得下下来都叫 video.mp4 / playlist.mp4
	if title := strings.TrimSpace(page.Title); title != "" {
		for i := range items {
			switch items[i].Kind {
			case "hls", "dash":
				if q := qualityDir(items[i].URL); q != "" {
					items[i].Name = sanitizeName(title+" - "+q) + ".mp4"
				} else {
					items[i].Name = sanitizeName(title) + ".mp4"
				}
			}
		}
	}
	return page, items, nil
}

// inspectConcurrency 限制同时探测的候选地址数，避免一次解析打出几十个请求。
// 候选探测是纯 RTT 等待，并发拉到 12 能把多候页面解析时间压掉一半左右。
const inspectConcurrency = 12

func (a *app) inspectCandidates(ctx context.Context, cands []cand, opts reqOpts) []Item {
	type result struct {
		item Item
		ok   bool
	}
	results := make(chan result, len(cands))
	sem := make(chan struct{}, inspectConcurrency)
	var wg sync.WaitGroup

	for _, c := range cands {
		wg.Add(1)
		go func(c cand) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				results <- result{}
				return
			}
			defer func() { <-sem }()

			switch classifyKind(c.URL, "") {
			case "hls":
				it := a.inspectManifest(ctx, "hls", c.URL, "", opts)
				it.Source = c.Source
				results <- result{it, true}
			case "dash":
				it := a.inspectManifest(ctx, "dash", c.URL, "", opts)
				it.Source = c.Source
				results <- result{it, true}
			default:
				kind := classifyKind(c.URL, "")
				if kind == "other" {
					kind = "video"
				}
				size, ctype, _, err := a.fetcher.headerInfo(ctx, c.URL, opts)
				if err != nil && size == 0 {
					results <- result{}
					return
				}
				// 地址看着像媒体、内容其实是网页（短链、跳转页）就不要
				if strings.Contains(strings.ToLower(ctype), "text/html") {
					results <- result{}
					return
				}
				results <- result{Item{
					Kind: kind, URL: c.URL, Name: nameFromURL(c.URL),
					Type: ctype, Size: size, Source: c.Source, Referer: biliDirectReferer(c.URL),
				}, true}
			}
		}(c)
	}
	wg.Wait()
	close(results)

	items := []Item{}
	for r := range results {
		if r.ok {
			items = append(items, r.item)
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if kindRank(items[i].Kind) != kindRank(items[j].Kind) {
			return kindRank(items[i].Kind) < kindRank(items[j].Kind)
		}
		return items[i].Size > items[j].Size
	})
	for i := range items {
		items[i].ID = fmt.Sprintf("i%d", i)
	}
	return items
}

// inspectManifest 拉取并解析 m3u8 / mpd 清单。两种格式只在解析器与提示文案上不同，
// 抓取、鉴权、档位排序都共用一份。
func (a *app) inspectManifest(ctx context.Context, kind, rawURL, ctype string, opts reqOpts) Item {
	label := "播放列表"
	if kind == "dash" {
		label = "清单"
	}
	name := nameFromURL(rawURL)
	if kind == "hls" {
		if q := qualityDir(rawURL); q != "" {
			name = q + "-" + name
		}
	}
	it := Item{Kind: kind, URL: rawURL, Name: name, Type: ctype, Source: "直链"}
	resp, body, err := a.fetcher.do(ctx, rawURL, withMax(opts.child(), 2<<20))
	if err != nil {
		it.Note = label + "读取失败：" + err.Error()
		return it
	}
	if resp.StatusCode >= 400 {
		it.Note = fmt.Sprintf("%s HTTP %d", label, resp.StatusCode)
		return it
	}
	if kind == "dash" {
		info := parseMPD(body)
		it.DRM = info.DRM
		for _, r := range info.Reps {
			it.Variants = append(it.Variants, Variant{
				URL: rawURL, Bandwidth: r.Bandwidth, Width: r.Width, Height: r.Height,
				Codecs: r.Codecs, Label: repLabel(r),
			})
		}
		sortVariants(it.Variants)
		if len(it.Variants) > 0 {
			it.Width, it.Height = it.Variants[0].Width, it.Variants[0].Height
		}
		it.Note = fmt.Sprintf("%d 个档位，下载需要 ffmpeg", len(it.Variants))
		return it
	}
	pl, err := parseM3U8(body, rawURL)
	if err != nil {
		it.Note = err.Error()
		return it
	}
	it.DRM = pl.DRM
	if pl.Master {
		for _, v := range pl.Variants {
			it.Variants = append(it.Variants, Variant{
				URL: v.URL, Bandwidth: v.Bandwidth, Width: v.Width, Height: v.Height,
				Codecs: v.Codecs, Label: variantLabel(v),
			})
		}
		sortVariants(it.Variants)
		if len(it.Variants) > 0 {
			it.Width = it.Variants[0].Width
			it.Height = it.Variants[0].Height
			it.Bandwidth = it.Variants[0].Bandwidth
		}
		it.Note = fmt.Sprintf("%d 个清晰度可选", len(it.Variants))
		return it
	}
	it.Segments = len(pl.Segments)
	if !pl.EndList {
		it.Note = "直播流：只能抓当前已列出的分片"
	} else {
		it.Note = fmt.Sprintf("%d 个分片", len(pl.Segments))
	}
	if pl.Init != nil {
		it.Note += "，fMP4"
	}
	return it
}

func sortVariants(v []Variant) {
	sort.SliceStable(v, func(i, j int) bool { return v[i].Bandwidth > v[j].Bandwidth })
}

// qualityDir 从路径里识别 480p / 720p / 1080p 这类清晰度目录，用来区分同名播放列表。
var qualityDirRe = regexp.MustCompile(`^\d{3,4}p$`)

func qualityDir(rawURL string) string {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return ""
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(segs) < 2 {
		return ""
	}
	parent := strings.ToLower(segs[len(segs)-2])
	if qualityDirRe.MatchString(parent) {
		return parent
	}
	return ""
}

// mediaLabel 拼档位说明：分辨率 · 码率 · 额外信息。
func mediaLabel(width, height, bandwidth int, extra string) string {
	parts := make([]string, 0, 3)
	if width > 0 && height > 0 {
		parts = append(parts, fmt.Sprintf("%dx%d", width, height))
	}
	if bandwidth > 0 {
		parts = append(parts, fmt.Sprintf("%d kbps", bandwidth/1000))
	}
	if extra != "" {
		parts = append(parts, extra)
	}
	if len(parts) == 0 {
		return "未知档位"
	}
	return strings.Join(parts, " · ")
}

func variantLabel(v hlsVariant) string { return mediaLabel(v.Width, v.Height, v.Bandwidth, v.Codecs) }

func repLabel(r mpdRep) string {
	return mediaLabel(r.Width, r.Height, r.Bandwidth, strings.TrimPrefix(r.MimeType, "video/"))
}
