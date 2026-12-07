package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// navCheck 用 B 站 nav 接口验证 Cookie 是否有效（顺带看大会员状态）。
func (ad *biliAdapter) navCheck(ctx context.Context, userCookie string) (map[string]any, error) {
	body, err := ad.apiGet(ctx, "https://api.bilibili.com/x/web-interface/nav", reqOpts{Cookie: userCookie})
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			IsLogin   bool   `json:"isLogin"`
			Uname     string `json:"uname"`
			VipStatus int    `json:"vipStatus"`
			VipType   int    `json:"vipType"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	return map[string]any{
		"isLogin": parsed.Data.IsLogin,
		"uname":   parsed.Data.Uname,
		"vip":     parsed.Data.VipStatus == 1,
		"code":    parsed.Code,
		"message": parsed.Message,
	}, nil
}

// handleBiliCheck 让人一眼看出 Cookie 到底有没有用。
func (a *app) handleBiliCheck(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSpace(r.URL.Query().Get("cookie"))
	if raw == "" {
		raw = a.settings.Get().DefaultCookie
	}
	cookie := normalizeCookie(raw)
	if cookie == "" {
		writeErr(w, http.StatusBadRequest, errString("没填 Cookie：先登录 bilibili.com，F12 → Application → Cookies 里复制 SESSDATA，格式为 SESSDATA=一大串"))
		return
	}
	if a.bili == nil {
		a.bili = &biliAdapter{a: a}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	out, err := a.bili.navCheck(ctx, cookie)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": out, "cookieUsed": maskCookie(cookie)})
}

// maskCookie 只露出每个键的前后几位，避免把凭据打到页面上。
func maskCookie(c string) string {
	parts := strings.Split(c, ";")
	keys := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if i := strings.IndexByte(p, '='); i > 0 {
			v := p[i+1:]
			if len(v) > 8 {
				v = v[:4] + "…" + v[len(v)-4:]
			}
			keys = append(keys, p[:i]+"="+v)
		}
	}
	return strings.Join(keys, "; ")
}
