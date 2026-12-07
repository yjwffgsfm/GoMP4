package main

import (
	"net"
	"net/http"
	"strings"
)

// handleDNS 用来看某个域名最终会被解析到哪个 IP（排查投毒用）。
func (a *app) handleDNS(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		writeErr(w, http.StatusBadRequest, errString("缺少 name 参数，例如 /api/dns?name=missav123.com"))
		return
	}
	host := normalizeHost(name)
	pinned := a.hosts.lookup(host)
	cands := a.doh.lookup(r.Context(), host)

	// 实际会用哪个 IP：pin 优先，其次才是 DoH 校验出来的
	working := net.IP(nil)
	source := ""
	if len(pinned) > 0 {
		working = pinned[0]
		source = "hosts pin"
	} else if ip := a.doh.resolve(r.Context(), host, "443"); ip != nil {
		working = ip
		source = "DoH"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"name":     host,
		"pinned":   ipStrings(pinned),
		"doh":      ipStrings(cands),
		"working":  ipString(working),
		"source":   source,
		"dohUrls":  a.doh.String(),
		"poisoned": poisonedCount(cands),
	})
}

func ipStrings(ips []net.IP) []string {
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return out
}

func ipString(ip net.IP) string {
	if ip == nil {
		return ""
	}
	return ip.String()
}

func poisonedCount(ips []net.IP) int {
	n := 0
	for _, ip := range ips {
		if poisonedIP(ip) {
			n++
		}
	}
	return n
}
