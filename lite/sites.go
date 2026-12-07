package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// B 站页面 HTML 对机房 IP 直接返回 412，只能走官方 API。
// API 需要：正常的 Chrome UA、Referer/Origin 指向 B 站、以及一个 buvid3 匿名 Cookie。

var bvRe = regexp.MustCompile(`(BV[0-9A-Za-z]{10})`)

var avRe = regexp.MustCompile(`(?i)/(?:video/)?av(\d{6,})`)

const biliReferer = "https://www.bilibili.com/"

var biliQuality = map[int]string{
	127: "8K", 126: "杜比视界", 125: "HDR", 120: "4K", 116: "1080P60",
	112: "1080P+", 80: "1080P", 74: "720P60", 64: "720P", 32: "480P", 16: "360P", 6: "240P",
}

type biliAdapter struct {
	a     *app
	mu    sync.Mutex
	buvid string
}

func randomUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%X-%X-%X-%X-%X", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// buvid3 每个进程固定一个，避免频繁变动被风控。
func (ad *biliAdapter) buvid3() string {
	ad.mu.Lock()
	defer ad.mu.Unlock()
	if ad.buvid == "" {
		ad.buvid = randomUUID() + "infoc"
	}
	return ad.buvid
}

func (ad *biliAdapter) cookie(userCookie string) string {
	if strings.Contains(userCookie, "buvid3=") {
		return userCookie
	}
	c := "buvid3=" + ad.buvid3()
	if strings.TrimSpace(userCookie) != "" {
		c += "; " + userCookie
	}
	return c
}

func (ad *biliAdapter) apiGet(ctx context.Context, target string, opts reqOpts) ([]byte, error) {
	o := reqOpts{
		UA:      opts.UA,
		Cookie:  ad.cookie(opts.Cookie),
		Referer: biliReferer,
	}
	req := o
	req.Referer = opts.Referer
	if req.Referer == "" || !strings.Contains(req.Referer, "bilibili") {
		req.Referer = biliReferer
	}
	resp, body, err := ad.a.fetcher.do(ctx, target, reqOpts{Cookie: o.Cookie, Referer: req.Referer, UA: o.UA, MaxBytes: 4 << 20})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("B站接口返回 HTTP %d", resp.StatusCode)
	}
	return body, nil
}

// matches 判断这个地址该不该交给 B 站适配器。
func (ad *biliAdapter) matches(u *url.URL) bool {
	host := strings.ToLower(u.Host)
	switch {
	case host == "b23.tv" || strings.HasSuffix(host, ".b23.tv"):
		return true
	case strings.HasSuffix(host, "bilibili.com"):
		return strings.Contains(u.Path, "/video/") || strings.Contains(u.Path, "/list/")
	case strings.HasSuffix(host, ".bilivideo.com") || strings.HasSuffix(host, ".hdslb.com"):
		return true
	}
	return false
}

type biliViewData struct {
	Bvid     string     `json:"bvid"`
	Title    string     `json:"title"`
	Cid      int64      `json:"cid"`
	Pages    []biliPage `json:"pages"`
	Duration int        `json:"duration"`
}

type biliPage struct {
	Cid      int64  `json:"cid"`
	Page     int    `json:"page"`
	Part     string `json:"part"`
	Duration int    `json:"duration"`
}

type biliDashVideo struct {
	ID        int    `json:"id"`
	BaseURL   string `json:"baseUrl"`
	BaseURL2  string `json:"base_url"`
	Bandwidth int    `json:"bandwidth"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	Codecs    string `json:"codecs"`
	MimeType  string `json:"mimeType"`
}

type biliDashAudio struct {
	ID        int    `json:"id"`
	BaseURL   string `json:"baseUrl"`
	BaseURL2  string `json:"base_url"`
	Bandwidth int    `json:"bandwidth"`
	MimeType  string `json:"mimeType"`
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// probe 处理 B 站视频页：拿标题、分P、音视频地址。
func (ad *biliAdapter) probe(ctx context.Context, rawURL string, opts reqOpts) (*pageInfo, []Item, error) {
	target := rawURL
	if u, err := url.Parse(rawURL); err == nil && strings.Contains(strings.ToLower(u.Host), "b23.tv") {
		// 短链：跟随一次跳转拿到真实地址
		resp, _, err := ad.a.fetcher.do(ctx, rawURL, reqOpts{UA: opts.UA, MaxBytes: 1 << 20})
		if err == nil && resp.Request != nil && resp.Request.URL != nil {
			target = resp.Request.URL.String()
		}
	}
	m := bvRe.FindString(target)
	viewURL := ""
	if m != "" {
		viewURL = "https://api.bilibili.com/x/web-interface/view?bvid=" + m
	} else if av := avRe.FindStringSubmatch(target); len(av) == 2 {
		viewURL = "https://api.bilibili.com/x/web-interface/view?aid=" + av[1]
	} else {
		return nil, nil, fmt.Errorf("这个 B 站地址里没有解析到 BV/av 号")
	}

	body, err := ad.apiGet(ctx, viewURL, opts)
	if err != nil {
		return nil, nil, err
	}
	var view struct {
		Code    int          `json:"code"`
		Message string       `json:"message"`
		Data    biliViewData `json:"data"`
	}
	if err := json.Unmarshal(body, &view); err != nil {
		return nil, nil, fmt.Errorf("B站接口返回内容无法解析")
	}
	if view.Code != 0 {
		return nil, nil, fmt.Errorf("B站接口返回 %d：%s", view.Code, view.Message)
	}

	page := &pageInfo{URL: target, Title: strings.TrimSpace(view.Data.Title)}
	if page.Title == "" {
		page.Title = m
	}

	pages := view.Data.Pages
	if len(pages) == 0 {
		pages = []biliPage{{Cid: view.Data.Cid, Page: 1}}
	}
	if len(pages) > 12 {
		pages = pages[:12]
	}

	idParam := "bvid=" + view.Data.Bvid
	items := []Item{}
	for _, p := range pages {
		apiURL := fmt.Sprintf("https://api.bilibili.com/x/player/playurl?%s&cid=%d&qn=127&fnval=4048&fourk=1", idParam, p.Cid)
		dat, err := ad.apiGet(ctx, apiURL, opts)
		if err != nil {
			continue
		}
		var play struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Data    struct {
				Quality int `json:"quality"`
				Dash    struct {
					Video []biliDashVideo `json:"video"`
					Audio []biliDashAudio `json:"audio"`
				} `json:"dash"`
			} `json:"data"`
		}
		if err := json.Unmarshal(dat, &play); err != nil || play.Code != 0 {
			continue
		}
		dash := play.Data.Dash
		if len(dash.Video) == 0 {
			continue
		}

		// 同一清晰度可能有 avc/hvc/av1 多个编码，优先 avc1
		best := map[int]biliDashVideo{}
		for _, v := range dash.Video {
			cur, ok := best[v.ID]
			if !ok || codecRank(v.Codecs) < codecRank(cur.Codecs) ||
				(codecRank(v.Codecs) == codecRank(cur.Codecs) && v.Bandwidth > cur.Bandwidth) {
				best[v.ID] = v
			}
		}
		var audio *biliDashAudio
		for i := range dash.Audio {
			a := dash.Audio[i]
			if audio == nil || a.Bandwidth > audio.Bandwidth {
				audio = &a
			}
		}

		name := sanitizeName(page.Title)
		if len(pages) > 1 {
			part := strings.TrimSpace(p.Part)
			if part != "" {
				name = sanitizeName(fmt.Sprintf("%s - P%d %s", page.Title, p.Page, part))
			} else {
				name = sanitizeName(fmt.Sprintf("%s - P%d", page.Title, p.Page))
			}
		}

		for _, v := range best {
			label := biliQuality[v.ID]
			if label == "" {
				label = fmt.Sprintf("%dp", v.Height)
			}
			it := Item{
				Kind:      "mux",
				URL:       firstNonEmpty(v.BaseURL, v.BaseURL2),
				Name:      name + ".mp4",
				Width:     v.Width,
				Height:    v.Height,
				Bandwidth: v.Bandwidth,
				Referer:   biliReferer,
				Type:      v.MimeType,
				Note:      fmt.Sprintf("%s · %s · 音视频分离，下载后自动合并", label, firstCodec(v.Codecs)),
				Source:    "B站接口",
			}
			if audio != nil {
				it.AudioURL = firstNonEmpty(audio.BaseURL, audio.BaseURL2)
			}
			items = append(items, it)
		}
		if audio != nil {
			items = append(items, Item{
				Kind:      "audio",
				URL:       firstNonEmpty(audio.BaseURL, audio.BaseURL2),
				Name:      name + ".m4a",
				Referer:   biliReferer,
				Type:      audio.MimeType,
				Bandwidth: audio.Bandwidth,
				Note:      "纯音频",
				Source:    "B站接口",
			})
		}
	}

	if len(items) == 0 {
		return page, nil, fmt.Errorf("没拿到播放地址（可能需要在高级选项里填自己的 Cookie，或视频有地区/会员限制）")
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Kind != items[j].Kind {
			return items[i].Kind == "mux"
		}
		if items[i].Height != items[j].Height {
			return items[i].Height > items[j].Height
		}
		return items[i].Bandwidth > items[j].Bandwidth
	})
	for i := range items {
		items[i].ID = fmt.Sprintf("i%d", i)
	}
	return page, items, nil
}

func codecRank(codecs string) int {
	c := strings.ToLower(codecs)
	switch {
	case strings.HasPrefix(c, "avc1"):
		return 0
	case strings.HasPrefix(c, "hvc1"), strings.HasPrefix(c, "hev1"):
		return 1
	case strings.HasPrefix(c, "av01"):
		return 2
	}
	return 3
}

func firstCodec(codecs string) string {
	if codecs == "" {
		return "未知编码"
	}
	parts := strings.SplitN(codecs, ".", 2)
	return parts[0]
}

// probeSite 先过一遍站点适配器；返回 handled=false 时走通用抓取。
func (a *app) probeSite(ctx context.Context, rawURL string, opts reqOpts, deep bool) (*pageInfo, []Item, bool, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, nil, false, nil
	}
	if a.bili == nil {
		a.bili = &biliAdapter{a: a}
	}
	if a.bili.matches(u) {
		// 直接贴 CDN 地址时不走视频页逻辑
		host := strings.ToLower(u.Host)
		if strings.HasSuffix(host, ".bilivideo.com") || strings.HasSuffix(host, ".hdslb.com") {
			return nil, nil, false, nil
		}
		page, items, err := a.bili.probe(ctx, rawURL, opts)
		return page, items, true, err
	}
	return nil, nil, false, nil
}

// biliDirectReferer 给直链补上 B 站 Referer（CDN 不带 Referer 会 403）。
func biliDirectReferer(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Host)
	if strings.HasSuffix(host, ".bilivideo.com") || strings.HasSuffix(host, ".hdslb.com") ||
		strings.HasSuffix(host, ".bilibili.com") {
		return biliReferer
	}
	return ""
}
