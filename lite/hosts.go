package main

import (
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// hostsMap 读取 /etc/hosts（以及容器里额外放的一份）里的静态域名映射。
// 优先级最高：手工 pin 的 IP 应该压过 DoH 和系统 DNS。
type hostsMap struct {
	mu    sync.Mutex
	data  map[string][]net.IP
	exp   time.Time
	files []string
}

func newHostsMap(files []string) *hostsMap {
	return &hostsMap{files: files, data: map[string][]net.IP{}}
}

func (h *hostsMap) lookup(host string) []net.IP {
	if h == nil {
		return nil
	}
	key := normalizeHost(host)
	h.mu.Lock()
	fresh := time.Now().Before(h.exp)
	ips := h.data[key]
	h.mu.Unlock()
	if fresh {
		return ips
	}
	h.reload()
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.data[key]
}

func normalizeHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
}

func (h *hostsMap) reload() {
	m := map[string][]net.IP{}
	// 按文件顺序逐个合并，后面的文件覆盖前面的同名条目。
	// 于是 ./config/hosts 里写的 IP 会压过 /etc/hosts（也就是 compose 的 extra_hosts）。
	for _, f := range h.files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		fileMap := map[string][]net.IP{}
		for _, raw := range strings.Split(string(data), "\n") {
			line := strings.TrimSpace(raw)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if i := strings.IndexByte(line, '#'); i >= 0 {
				line = strings.TrimSpace(line[:i])
			}
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			ip := net.ParseIP(fields[0])
			if ip == nil {
				continue
			}
			for _, name := range fields[1:] {
				key := normalizeHost(name)
				fileMap[key] = append(fileMap[key], ip)
			}
		}
		for key, ips := range fileMap {
			m[key] = ips
		}
	}
	h.mu.Lock()
	h.data = m
	h.exp = time.Now().Add(30 * time.Second)
	h.mu.Unlock()
}
