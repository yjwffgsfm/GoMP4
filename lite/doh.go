package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// dohResolver 解决「系统 DNS 被投毒」的问题：
//  1. 同时问多个 DoH 提供方，收集候选 IP；
//  2. 过滤掉明显的投毒地址（Facebook / Dropbox 网段这类）；
//  3. 用带 SNI 的 TLS 握手实测每个候选，证书对得上才算数；
//  4. 把验证通过的 IP 缓存 10 分钟，之后的连接直接用。
type dohResolver struct {
	endpoints []string
	client    *http.Client
	insecure  bool

	mu    sync.Mutex
	cands map[string]candEntry
	good  map[string]goodEntry
}

type candEntry struct {
	ips []net.IP
	exp time.Time
}

type goodEntry struct {
	ip  net.IP
	exp time.Time
}

func newDoH(endpointList string, insecure bool) *dohResolver {
	eps := []string{}
	for _, raw := range strings.Split(endpointList, ",") {
		e := strings.TrimSpace(raw)
		if e == "" || e == "0" {
			continue
		}
		eps = append(eps, e)
	}
	if len(eps) == 0 {
		return nil
	}
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		MaxIdleConns:        8,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: 6 * time.Second,
	}
	return &dohResolver{
		endpoints: eps,
		insecure:  insecure,
		client:    &http.Client{Transport: tr, Timeout: 8 * time.Second},
		cands:     map[string]candEntry{},
		good:      map[string]goodEntry{},
	}
}

func (d *dohResolver) String() string {
	if d == nil {
		return "关闭"
	}
	return strings.Join(d.endpoints, " , ")
}

// poisonedIP 识别常见的投毒/劫持地址：Facebook、Dropbox 等被拿来当黑洞的网段。
func poisonedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() {
		return true
	}
	v4 := ip.To4()
	if v4 == nil {
		// 2a03:2880::/32 是 Facebook 的 IPv6，投毒常拿它冒充
		return strings.HasPrefix(strings.ToLower(ip.String()), "2a03:2880")
	}
	blocks := []string{
		"31.13.24.0/21", "31.13.64.0/18", "66.220.144.0/20", "69.171.224.0/19",
		"157.240.0.0/16", "173.252.64.0/18", "179.60.192.0/22", "185.60.216.0/22",
		"204.15.20.0/22", "108.160.160.0/20", "162.125.0.0/16", "45.58.64.0/20",
	}
	for _, b := range blocks {
		if _, cidr, err := net.ParseCIDR(b); err == nil && cidr.Contains(v4) {
			return true
		}
	}
	return false
}

func (d *dohResolver) queryOne(ctx context.Context, ep, host string) []net.IP {
	q := ep
	sep := "?"
	if strings.Contains(q, "?") {
		sep = "&"
	}
	q += sep + "name=" + url.QueryEscape(host) + "&type=A"

	req, err := http.NewRequestWithContext(ctx, "GET", q, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/dns-json")
	resp, err := d.client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil
	}
	var parsed struct {
		Answer []struct {
			Type int    `json:"type"`
			Data string `json:"data"`
		} `json:"Answer"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil
	}
	out := []net.IP{}
	for _, a := range parsed.Answer {
		if a.Type != 1 {
			continue
		}
		if ip := net.ParseIP(strings.TrimSpace(a.Data)); ip != nil && !poisonedIP(ip) {
			out = append(out, ip)
		}
	}
	return out
}

// lookup 汇总多个 DoH 的答案（已过滤投毒地址）。
func (d *dohResolver) lookup(ctx context.Context, host string) []net.IP {
	if d == nil {
		return nil
	}
	key := normalizeHost(host)
	d.mu.Lock()
	if e, ok := d.cands[key]; ok && time.Now().Before(e.exp) {
		d.mu.Unlock()
		return e.ips
	}
	d.mu.Unlock()

	// 多个 DoH 并发问，谁先给答案就先收
	type result struct{ ips []net.IP }
	ch := make(chan result, len(d.endpoints))
	for _, ep := range d.endpoints {
		go func(ep string) {
			ch <- result{ips: d.queryOne(ctx, ep, host)}
		}(ep)
	}
	seen := map[string]bool{}
	out := []net.IP{}
	for range d.endpoints {
		r := <-ch
		for _, ip := range r.ips {
			if seen[ip.String()] {
				continue
			}
			seen[ip.String()] = true
			out = append(out, ip)
		}
	}
	if len(out) == 0 {
		return nil
	}
	d.mu.Lock()
	d.cands[key] = candEntry{ips: out, exp: time.Now().Add(5 * time.Minute)}
	d.mu.Unlock()
	return out
}

func (d *dohResolver) goodIP(host string) (net.IP, bool) {
	if d == nil {
		return nil, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	e, ok := d.good[normalizeHost(host)]
	if !ok || time.Now().After(e.exp) {
		return nil, false
	}
	return e.ip, true
}

func (d *dohResolver) setGood(host string, ip net.IP) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.good[normalizeHost(host)] = goodEntry{ip: ip, exp: time.Now().Add(10 * time.Minute)}
	d.mu.Unlock()
}

func (d *dohResolver) clearGood(host string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	delete(d.good, normalizeHost(host))
	d.mu.Unlock()
}

// validate 用带 SNI 的 TLS 握手验证「这个 IP 真的是这个域名」。
func (d *dohResolver) validate(ctx context.Context, host string, ip net.IP, port string) bool {
	cfg := &tls.Config{ServerName: host, InsecureSkipVerify: d.insecure}
	dialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 4 * time.Second},
		Config:    cfg,
	}
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	conn, err := dialer.DialContext(cctx, "tcp", net.JoinHostPort(ip.String(), port))
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// resolve 返回最终可用的 IP：先看缓存，再逐个候选做 TLS 验证。
func (d *dohResolver) resolve(ctx context.Context, host, port string) net.IP {
	if d == nil {
		return nil
	}
	if ip, ok := d.goodIP(host); ok {
		return ip
	}
	for _, ip := range d.lookup(ctx, host) {
		if d.validate(ctx, host, ip, port) {
			d.setGood(host, ip)
			return ip
		}
	}
	return nil
}
