package main

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const appVersion = "1.4.3"

const defaultDoH = "https://doh.pub/dns-query,https://dns.alidns.com/resolve"

//go:embed web
var webFS embed.FS

func envStr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(key)); err == nil {
		return v
	}
	return def
}

type app struct {
	dlDir        string
	dataDir      string
	configDir    string
	settings     *settingsStore
	tasks        *taskManager
	fetcher      *fetcher
	basicAuth    string
	allowPrivate bool
	directConns  int
	bili         *biliAdapter
	doh          *dohResolver
	hosts        *hostsMap
}

func main() {
	a := &app{
		dlDir:        envStr("DOWNLOAD_DIR", "/download"),
		dataDir:      envStr("DATA_DIR", "/data"),
		configDir:    envStr("CONFIG_DIR", "/config"),
		basicAuth:    envStr("BASIC_AUTH", ""),
		allowPrivate: envStr("ALLOW_PRIVATE", "0") == "1",
	}
	for _, d := range []string{a.dlDir, a.dataDir, filepath.Join(a.dataDir, "tmp"), a.configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			log.Fatalf("创建目录失败 %s: %v", d, err)
		}
	}
	a.settings = newSettingsStore(filepath.Join(a.configDir, "settings.json"), envInt("CONCURRENCY", 8), envStr("USER_AGENT", ""))
	a.doh = newDoH(envStr("DOH_URL", defaultDoH), envStr("INSECURE_TLS", "0") == "1")
	a.hosts = newHostsMap([]string{"/etc/hosts", filepath.Join(a.configDir, "hosts")})
	a.fetcher = newFetcher(a.allowPrivate, envStr("INSECURE_TLS", "0") == "1", a.settings.Agent(), envStr("PROXY_URL", ""), a.doh, a.hosts)
	a.bili = &biliAdapter{a: a}
	a.directConns = envInt("DIRECT_CONNECTIONS", 4)
	if a.directConns < 1 {
		a.directConns = 1
	}
	if a.directConns > 16 {
		a.directConns = 16
	}
	a.tasks = newTaskManager(a)
	pruneTempDirs(filepath.Join(a.dataDir, "tmp"), 7*24*time.Hour)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", a.handleHealth)
	mux.HandleFunc("GET /api/dns", a.handleDNS)
	mux.HandleFunc("GET /api/bili/check", a.handleBiliCheck)
	mux.HandleFunc("POST /api/probe", a.handleProbe)
	mux.HandleFunc("POST /api/probe/expand", a.handleExpand)
	mux.HandleFunc("POST /api/download", a.handleDownload)
	mux.HandleFunc("POST /api/convert", a.handleConvert)
	mux.HandleFunc("POST /api/extract", a.handleExtract)
	mux.HandleFunc("GET /api/header-rules", a.handleHeaderRules)
	mux.HandleFunc("PUT /api/header-rules", a.handleHeaderRules)
	mux.HandleFunc("DELETE /api/header-rules", a.handleHeaderRules)
	mux.HandleFunc("POST /api/parse-curl", a.handleParseCurl)
	mux.HandleFunc("GET /api/tasks", a.handleTasks)
	mux.HandleFunc("POST /api/tasks/{id}/cancel", a.handleCancel)
	mux.HandleFunc("POST /api/tasks/{id}/pause", a.handlePause)
	mux.HandleFunc("POST /api/tasks/{id}/resume", a.handleResume)
	mux.HandleFunc("DELETE /api/tasks/{id}", a.handleDeleteTask)
	mux.HandleFunc("GET /api/files", a.handleFiles)
	mux.HandleFunc("DELETE /api/files", a.handleDeleteFile)
	mux.HandleFunc("GET /files/{name}", a.handleGetFile)
	mux.HandleFunc("GET /api/settings", a.handleGetSettings)
	mux.HandleFunc("PUT /api/settings", a.handlePutSettings)
	mux.HandleFunc("/", a.handleStatic)

	addr := ":" + envStr("PORT", "8090")
	srv := &http.Server{
		Addr:              addr,
		Handler:           withLogging(withSecurityHeaders(withBasicAuth(a.basicAuth, mux))),
		ReadHeaderTimeout: 15 * time.Second,
	}
	log.Printf("GoMP4 %s 启动 | 监听 %s | 下载目录 %s | ffmpeg %v | 内网放行 %v | 自动转 MP4 %v | DoH %v",
		appVersion, addr, a.dlDir, a.ffmpegAvailable(), a.allowPrivate, a.settings.Get().AutoRemux, a.doh.String())
	loadStatic() // 启动时就把页面读进内存、算好 ETag/gzip

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("服务异常退出：%v", err)
	}
	a.tasks.flush()
}

// ---- 中间件 ----

func withBasicAuth(creds string, next http.Handler) http.Handler {
	if creds == "" {
		return next
	}
	parts := strings.SplitN(creds, ":", 2)
	if len(parts) != 2 || parts[0] == "" {
		log.Printf("BASIC_AUTH 格式应为 用户名:密码，已忽略")
		return next
	}
	user, pass := parts[0], parts[1]
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" {
			next.ServeHTTP(w, r)
			return
		}
		u, p, ok := r.BasicAuth()
		if !ok || subtle.ConstantTimeCompare([]byte(u), []byte(user)) != 1 ||
			subtle.ConstantTimeCompare([]byte(p), []byte(pass)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="GoMP4"`)
			http.Error(w, "需要登录", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// 页面只加载自己的脚本与样式；style-src 放行 inline 是因为列表里用了行内宽度。
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; media-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'self'"

// withSecurityHeaders 关掉 MIME 嗅探与跨站引用，页面只允许同源内嵌（播放器用）。
func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		next.ServeHTTP(w, r)
	})
}

func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		// 解析是长请求：先记到达，再记完成。卡住时能一眼看出请求到底有没有进来。
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/probe") {
			log.Printf("解析请求到达 | %s", r.URL.Path)
		}
		next.ServeHTTP(w, r)
		if !strings.HasPrefix(r.URL.Path, "/api/tasks") {
			log.Printf("%s %s %.0fms", r.Method, r.URL.Path, time.Since(start).Seconds()*1000)
		}
	})
}

// ---- 通用响应 ----

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("请求体解析失败：%v", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	msg := "未知错误"
	if err != nil {
		msg = err.Error()
	}
	writeJSON(w, code, map[string]any{"ok": false, "error": msg})
}

// ---- 接口 ----

func (a *app) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"version":  appVersion,
		"ffmpeg":   a.ffmpegAvailable(),
		"ytdlp":    a.ytdlpAvailable(),
		"diskFree": diskFree(a.dlDir),
		"auth":     a.basicAuth != "",
	})
}

func (a *app) handleProbe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL       string `json:"url"`
		Cookie    string `json:"cookie"`
		Referer   string `json:"referer"`
		UserAgent string `json:"userAgent"`
		Headers   string `json:"headers"`
		Proxy     string `json:"proxy"`
		Engine    string `json:"engine"`
		Deep      bool   `json:"deep"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	req.URL = strings.TrimSpace(req.URL)
	if req.URL == "" {
		writeErr(w, http.StatusBadRequest, errString("请填写网址"))
		return
	}
	if !strings.HasPrefix(req.URL, "http://") && !strings.HasPrefix(req.URL, "https://") {
		req.URL = "https://" + req.URL
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()

	cookie := normalizeCookie(req.Cookie)
	if cookie == "" {
		cookie = normalizeCookie(a.settings.Get().DefaultCookie)
	}
	// 没填自定义头时，用这个域名上次成功的那套
	usedRule := ""
	if strings.TrimSpace(req.Headers) == "" {
		if rule := a.settings.HeaderRule(hostOf(req.URL)); rule != "" {
			// 解析页面时不要用旧规则里的 referer，否则换视频会带错来源页
			req.Headers = stripRefererRule(rule)
			usedRule = hostOf(req.URL)
		}
	}
	opts := reqOpts{
		Cookie:  cookie,
		Referer: req.Referer,
		UA:      req.UserAgent,
		Headers: parseHeaderLines(req.Headers),
		Proxy:   req.Proxy,
	}

	var page *pageInfo
	var items []Item
	var err error
	if strings.EqualFold(req.Engine, "ytdlp") {
		page, items, err = a.probeYtdlp(ctx, req.URL, opts)
	} else {
		page, items, err = a.probe(ctx, req.URL, opts, req.Deep)
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	// 成功了就把这套自定义头记住，下次同域名自动带上
	if strings.TrimSpace(req.Headers) != "" {
		a.settings.RememberHeaders(hostOf(req.URL), filterHeaderText(req.Headers))
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "page": page, "items": items, "usedRule": usedRule, "headersUsed": req.Headers})
}

func (a *app) handleExpand(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL     string `json:"url"`
		Cookie  string `json:"cookie"`
		Referer string `json:"referer"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	cookie := normalizeCookie(req.Cookie)
	if cookie == "" {
		cookie = normalizeCookie(a.settings.Get().DefaultCookie)
	}
	pl, err := a.fetchPlaylist(ctx, req.URL, reqOpts{Cookie: cookie, Referer: req.Referer})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	out := []Variant{}
	for _, v := range pl.Variants {
		out = append(out, Variant{URL: v.URL, Bandwidth: v.Bandwidth, Width: v.Width, Height: v.Height, Codecs: v.Codecs, Label: variantLabel(v)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "variants": out, "drm": pl.DRM})
}

func (a *app) handleTasks(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tasks": a.tasks.list()})
}

func (a *app) handleCancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !a.tasks.cancel(id) {
		writeErr(w, http.StatusNotFound, errString("任务不存在"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *app) handlePause(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !a.tasks.pause(id) {
		writeErr(w, http.StatusBadRequest, errString("任务不在运行中"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleResume 在原任务上接着下：保留任务 ID 与进度，不会另开一条新任务。
func (a *app) handleResume(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Cookie    string `json:"cookie"`
		UserAgent string `json:"userAgent"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	t, err := a.tasks.begin(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	cookie := normalizeCookie(body.Cookie)
	if cookie == "" {
		cookie = normalizeCookie(a.settings.Get().DefaultCookie)
	}
	snap := t.snapshot()
	name := snap.ReqName
	if name == "" {
		// 1.3.6 之前的任务没存原始名字，用当前名字去掉扩展名兜底
		name = strings.TrimSuffix(snap.Name, filepath.Ext(snap.Name))
	}
	a.runTask(t, downloadReq{
		URL: snap.URL, Kind: snap.Kind, Variant: snap.Variant, Name: name,
		Cookie: cookie, UA: body.UserAgent, Referer: snap.Referer, Headers: snap.HeadersRaw,
		Proxy: snap.Proxy, Subdir: snap.Subdir, Format: snap.Format, AudioURL: snap.AudioURL,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": snap.ID})
}

func (a *app) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !a.tasks.remove(id) {
		writeErr(w, http.StatusNotFound, errString("任务不存在"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *app) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "settings": a.settings.Get(), "ffmpeg": a.ffmpegAvailable()})
}

func (a *app) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	// 只覆盖请求里带了字段的项，没带的沿用当前值，避免半份请求把设置清零
	var patch struct {
		Concurrency    *int    `json:"concurrency"`
		UserAgent      *string `json:"userAgent"`
		AutoRemux      *bool   `json:"autoRemux"`
		SaveSubdir     *string `json:"saveSubdir"`
		DefaultCookie  *string `json:"defaultCookie"`
		DeleteSegments *bool   `json:"deleteSegments"`
	}
	if err := decodeJSON(r, &patch); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s := a.settings.Get()
	if patch.Concurrency != nil {
		s.Concurrency = *patch.Concurrency
	}
	if patch.UserAgent != nil {
		s.UserAgent = *patch.UserAgent
	}
	if patch.AutoRemux != nil {
		s.AutoRemux = *patch.AutoRemux
	}
	if patch.SaveSubdir != nil {
		s.SaveSubdir = *patch.SaveSubdir
	}
	if patch.DefaultCookie != nil {
		s.DefaultCookie = *patch.DefaultCookie
	}
	if patch.DeleteSegments != nil {
		s.DeleteSegments = *patch.DeleteSegments
	}
	if err := a.settings.Set(s); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "settings": a.settings.Get()})
}
