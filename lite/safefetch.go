package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const defaultUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

var errPrivateTarget = errors.New("目标地址指向内网/本机，已拒绝（需要时设 ALLOW_PRIVATE=1）")

// outboundDialer 全局复用；每次拨号都新建一个 Dialer 没必要，还会丢掉复用信息。
var outboundDialer = &net.Dialer{Timeout: 6 * time.Second, KeepAlive: 30 * time.Second}

// fetcher 是所有出网的唯一出口：限制协议、做 SSRF 检查、注入 UA/Cookie/Referer/自定义头。
// 代理按任务可选，所以这里按代理串缓存多套客户端。
type fetcher struct {
	ua           string
	allowPrivate bool
	insecure     bool
	doh          *dohResolver
	hosts        *hostsMap
	globalProxy  string
	// 关掉代理时用的环境代理开关
	useEnvProxy bool

	mu      sync.Mutex
	clients map[string]*http.Client
}

func newFetcher(allowPrivate, insecure bool, ua string, proxyURL string, doh *dohResolver, hosts *hostsMap) *fetcher {
	if ua == "" {
		ua = defaultUA
	}
	return &fetcher{
		ua:           ua,
		allowPrivate: allowPrivate,
		insecure:     insecure,
		doh:          doh,
		hosts:        hosts,
		globalProxy:  proxyURL,
		useEnvProxy:  proxyURL == "",
		clients:      map[string]*http.Client{},
	}
}

func (f *fetcher) transportFor(proxyMode string) (*http.Transport, error) {
	// proxyMode: "" = 跟随全局设置；"none" = 不用代理；其它 = 代理地址
	proxyTarget := proxyMode
	if proxyTarget == "" {
		proxyTarget = f.globalProxy
	}
	var proxyFn func(*http.Request) (*url.URL, error)
	proxySet := false
	switch strings.ToLower(strings.TrimSpace(proxyTarget)) {
	case "", "none", "direct", "off":
		if f.useEnvProxy && strings.TrimSpace(proxyTarget) == "" {
			proxyFn = http.ProxyFromEnvironment
		}
	default:
		pu, err := url.Parse(proxyTarget)
		if err != nil || pu.Host == "" {
			return nil, fmt.Errorf("代理地址格式不对：%s", proxyTarget)
		}
		proxyFn = http.ProxyURL(pu)
		proxySet = true
	}

	// 走代理时，代理服务器本身可能就是 127.0.0.1，不能按内网拦掉
	guardPrivate := f.allowPrivate || proxySet

	tr := &http.Transport{
		Proxy:               proxyFn,
		DialContext:         dialGuarded(guardPrivate, f.doh, f.hosts),
		MaxIdleConns:        256,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 15 * time.Second,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: f.insecure,
			MinVersion:         tls.VersionTLS12,
			// 贴近 Chrome 的 ClientHello
			CurvePreferences: []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384},
			// 只用 HTTP/1.1：Go 的 HTTP/2 指纹会被 Cloudflare 判成机器人（直接 403）
			NextProtos: []string{"http/1.1"},
		},
	}
	return tr, nil
}

func (f *fetcher) clientFor(proxyMode string) (*http.Client, error) {
	key := proxyMode
	if key == "" {
		key = "global:" + f.globalProxy
	}
	f.mu.Lock()
	if c, ok := f.clients[key]; ok {
		f.mu.Unlock()
		return c, nil
	}
	f.mu.Unlock()

	tr, err := f.transportFor(proxyMode)
	if err != nil {
		return nil, err
	}
	c := &http.Client{
		Transport: tr,
		Timeout:   0, // 下载不设总超时，靠 ctx 控制
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("跳转次数过多")
			}
			return nil
		},
	}
	f.mu.Lock()
	f.clients[key] = c
	f.mu.Unlock()
	return c, nil
}

// dialGuarded 决定「用哪个 IP 连」：
//  1. 手工 pin 的地址（/etc/hosts、./config/hosts）—— 直接信
//  2. 系统 DNS 答案干净就直接连 —— 快路径，绝大多数站点走这里
//  3. 系统 DNS 答案像投毒 / 连不上时，才去问 DoH 并挑一个 TLS 校验通过的
//  4. 最后再用系统 DNS 兜底试一次
func dialGuarded(allowPrivate bool, doh *dohResolver, hosts *hostsMap) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}

		checkPrivate := func(ips []net.IP) error {
			if allowPrivate {
				return nil
			}
			for _, ip := range ips {
				if isPrivateIP(ip) {
					return errPrivateTarget
				}
			}
			return nil
		}

		dialList := func(ips []net.IP) (net.Conn, []string) {
			var errs []string
			d := outboundDialer
			ordered := make([]net.IP, 0, len(ips))
			for _, ip := range ips {
				if ip.To4() != nil {
					ordered = append(ordered, ip)
				}
			}
			for _, ip := range ips {
				if ip.To4() == nil {
					ordered = append(ordered, ip)
				}
			}
			for _, ip := range ordered {
				c, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return c, nil
				}
				errs = append(errs, ip.String()+"："+err.Error())
			}
			return nil, errs
		}

		var errs []string

		// 地址本来就是 IP 时不用查 DNS，直接拨。
		if ip := net.ParseIP(host); ip != nil {
			if err := checkPrivate([]net.IP{ip}); err != nil {
				return nil, err
			}
			if c, e := dialList([]net.IP{ip}); c != nil {
				return c, nil
			} else {
				return nil, fmt.Errorf("连不上 %s（%s）", host, strings.Join(e, "；"))
			}
		}

		if pinned := hosts.lookup(host); len(pinned) > 0 {
			if err := checkPrivate(pinned); err != nil {
				return nil, err
			}
			if c, e := dialList(pinned); c != nil {
				return c, nil
			} else {
				errs = append(errs, e...)
			}
			return nil, fmt.Errorf("连不上 %s（%s）", host, strings.Join(errs, "；"))
		}

		sysAddrs, sysErr := net.DefaultResolver.LookupIPAddr(ctx, host)
		sysIPs := make([]net.IP, 0, len(sysAddrs))
		clean := len(sysAddrs) > 0
		for _, ia := range sysAddrs {
			sysIPs = append(sysIPs, ia.IP)
			if poisonedIP(ia.IP) {
				clean = false
			}
		}
		if sysErr != nil && len(sysIPs) == 0 {
			clean = false
		}
		if clean {
			if err := checkPrivate(sysIPs); err != nil {
				return nil, err
			}
			if c, e := dialList(sysIPs); c != nil {
				return c, nil
			} else {
				errs = append(errs, e...)
			}
			doh.clearGood(host)
		}

		if ip := doh.resolve(ctx, host, port); ip != nil {
			if err := checkPrivate([]net.IP{ip}); err != nil {
				return nil, err
			}
			if c, e := dialList([]net.IP{ip}); c != nil {
				return c, nil
			} else {
				errs = append(errs, e...)
				doh.clearGood(host)
			}
		}

		if !clean && len(sysIPs) > 0 {
			if err := checkPrivate(sysIPs); err != nil {
				return nil, err
			}
			if c, e := dialList(sysIPs); c != nil {
				return c, nil
			} else {
				errs = append(errs, e...)
			}
		}

		hint := ""
		if len(sysIPs) > 0 && !clean {
			hint = "。解析结果疑似被投毒：建议给容器配 PROXY_URL，或在 ./config/hosts 里手工写可用 IP"
		}
		if len(errs) == 0 {
			return nil, fmt.Errorf("无法解析域名 %s", host)
		}
		return nil, fmt.Errorf("连不上 %s（%s）%s", host, strings.Join(errs, "；"), hint)
	}
}

func isPrivateIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
		return true
	}
	return false
}

// checkRemoteTarget 外部程序（yt-dlp、ffmpeg）会自己发请求，不经过这里按 IP 拨号的守卫，
// 所以把地址交给它们之前先拦一道，避免被当成内网探测器使用。
func (a *app) checkRemoteTarget(ctx context.Context, rawURL string) error {
	if a.allowPrivate {
		return nil
	}
	host := hostOf(rawURL)
	if host == "" {
		return errString("地址无效")
	}
	if ip := net.ParseIP(host); ip != nil {
		if isPrivateIP(ip) {
			return errPrivateTarget
		}
		return nil
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return err
	}
	for _, ia := range ips {
		if isPrivateIP(ia.IP) {
			return errPrivateTarget
		}
	}
	return nil
}

// reqOpts 描述一次请求的可调参数。
type reqOpts struct {
	Method   string
	Cookie   string
	Referer  string
	UA       string
	Range    string
	MaxBytes int64
	Headers  map[string]string
	Proxy    string
}

// 不允许外部覆盖的头（由我们自己控制）
var lockedHeaders = map[string]bool{
	"host": true, "content-length": true, "connection": true,
	"transfer-encoding": true, "upgrade": true, "range": true,
}

func (f *fetcher) buildRequest(ctx context.Context, rawURL string, o reqOpts) (*http.Request, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("地址无效：%v", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("只支持 http / https 地址")
	}
	if u.Host == "" {
		return nil, errors.New("地址缺少主机名")
	}
	method := o.Method
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, err
	}
	ua := o.UA
	if ua == "" {
		ua = f.ua
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	if o.Cookie != "" {
		req.Header.Set("Cookie", o.Cookie)
	}
	if o.Referer != "" {
		req.Header.Set("Referer", o.Referer)
	}
	// 用户自定义头最后加，可以覆盖上面的默认值
	for k, v := range o.Headers {
		if k == "" || v == "" || lockedHeaders[strings.ToLower(k)] {
			continue
		}
		req.Header.Set(k, v)
	}
	if o.Range != "" {
		req.Header.Set("Range", o.Range)
	}
	return req, nil
}

// stream 返回未读取的响应，调用方负责关闭 Body。
func (f *fetcher) stream(ctx context.Context, rawURL string, o reqOpts) (*http.Response, error) {
	req, err := f.buildRequest(ctx, rawURL, o)
	if err != nil {
		return nil, err
	}
	client, err := f.clientFor(o.Proxy)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		log.Printf("上游返回 %d | %s | Referer=%q", resp.StatusCode, rawURL, req.Header.Get("Referer"))
	}
	return resp, nil
}

// do 读取一小段响应体（用于页面、播放列表、密钥）。
func (f *fetcher) do(ctx context.Context, rawURL string, o reqOpts) (*http.Response, []byte, error) {
	resp, err := f.stream(ctx, rawURL, o)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	limit := o.MaxBytes
	if limit <= 0 {
		limit = 1 << 20
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return resp, nil, err
	}
	return resp, body, nil
}

// headerInfo 用 Range: bytes=0-0 拿体积和类型，比 HEAD 更可靠。
func (f *fetcher) headerInfo(ctx context.Context, rawURL string, o reqOpts) (size int64, ctype string, disposition string, err error) {
	o.Range = "bytes=0-0"
	resp, err := f.stream(ctx, rawURL, o)
	if err != nil {
		return 0, "", "", err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	ctype = resp.Header.Get("Content-Type")
	disposition = resp.Header.Get("Content-Disposition")
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		if idx := strings.LastIndex(cr, "/"); idx >= 0 {
			if n, e := parseInt64(strings.TrimSpace(cr[idx+1:])); e == nil {
				size = n
			}
		}
	}
	if size == 0 && resp.ContentLength > 0 {
		size = resp.ContentLength
	}
	return size, ctype, disposition, nil
}
