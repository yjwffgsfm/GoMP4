package main

import (
	"net/http"
	"regexp"
	"sort"
	"strings"
)

// ---- 已保存的域名请求头：查 / 改 / 删 ----

func (a *app) handleHeaderRules(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		rules := a.settings.Get().HeaderRules
		hosts := make([]string, 0, len(rules))
		for h := range rules {
			hosts = append(hosts, h)
		}
		sort.Strings(hosts)
		list := make([]map[string]string, 0, len(hosts))
		for _, h := range hosts {
			list = append(list, map[string]string{"host": h, "headers": rules[h]})
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rules": list})

	case http.MethodPut:
		var req struct {
			Host    string `json:"host"`
			Headers string `json:"headers"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		host := normalizeHost(req.Host)
		if host == "" {
			writeErr(w, http.StatusBadRequest, errString("请填域名，例如 example.com"))
			return
		}
		if strings.ContainsAny(host, " /:") {
			writeErr(w, http.StatusBadRequest, errString("域名只要主机名，不要带 http://、路径或端口"))
			return
		}
		// 存之前过一遍过滤：缓存/优先级这类噪音头不写进规则
		clean := filterHeaderText(req.Headers)
		a.settings.RememberHeaders(host, clean)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "host": host, "headers": clean, "count": len(parseHeaderLines(clean))})

	case http.MethodDelete:
		host := normalizeHost(r.URL.Query().Get("host"))
		if host == "" {
			writeErr(w, http.StatusBadRequest, errString("缺少 host 参数"))
			return
		}
		a.settings.RememberHeaders(host, "")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	default:
		writeErr(w, http.StatusMethodNotAllowed, errString("不支持的方法"))
	}
}

// ---- 从浏览器复制的 cURL 里提取请求头 ----

var (
	curlHeaderRe = regexp.MustCompile(`(?:-H|--header)\s+('(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*")`)
	curlQuoteRe  = regexp.MustCompile(`^['"]|['"]$`)
)

// 这些头由程序自己控制、或对能否下载没有任何影响，不往规则里塞
// （UA 单独保留：有些站点会按 UA 判断）
var ignoredHeaderKeys = map[string]bool{
	// 由程序控制
	"host": true, "connection": true, "content-length": true,
	"content-type": true, "range": true, "te": true,
	// 协商类噪音
	"accept": true, "accept-encoding": true, "accept-language": true,
	// 浏览器缓存 / 优先级 / 追踪
	"cache-control": true, "pragma": true, "priority": true, "dnt": true,
	"save-data": true, "purpose": true, "upgrade-insecure-requests": true,
	"if-none-match": true, "if-modified-since": true,
	// 代理/来源链，服务端用不到
	"x-forwarded-for": true, "x-forwarded-host": true, "x-real-ip": true,
	"forwarded": true,
}


// filterHeaderText 按 ignoredHeaderKeys 过滤一遍规则文本，返回干净的多行内容。
func filterHeaderText(raw string) string {
	kept := []string{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.IndexByte(line, ':')
		if i <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:i])
		val := strings.TrimSpace(line[i+1:])
		if key == "" || val == "" {
			continue
		}
		low := strings.ToLower(key)
		if keep, ok := ignoredHeaderKeys[low]; ok && keep {
			continue
		}
		if strings.HasPrefix(low, "sec-") {
			continue
		}
		kept = append(kept, key+": "+val)
	}
	return strings.Join(kept, "\n")
}

// stripRefererRule 去掉规则里的 referer 行。
// 解析网页时，Referer 应该由「当前这一页」充当，而不是上一次保存的旧页面。
func stripRefererRule(raw string) string {
	kept := []string{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if i := strings.IndexByte(line, ':'); i > 0 {
			if strings.EqualFold(strings.TrimSpace(line[:i]), "referer") {
				continue
			}
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

func extractCurlHeaders(text string) []string {
	out := []string{}
	seen := map[string]bool{}
	add := func(line string) {
		line = strings.TrimSpace(line)
		i := strings.IndexByte(line, ':')
		if i <= 0 {
			return
		}
		key := strings.TrimSpace(line[:i])
		val := strings.TrimSpace(line[i+1:])
		if key == "" || val == "" {
			return
		}
		low := strings.ToLower(key)
		if ignored, ok := ignoredHeaderKeys[low]; ok && ignored {
			return
		}
		if strings.HasPrefix(low, "sec-") || strings.HasPrefix(low, ":") {
			return
		}
		if seen[low] {
			return
		}
		seen[low] = true
		out = append(out, key+": "+val)
	}

	// 1) 优先按 -H 参数抓
	matches := curlHeaderRe.FindAllStringSubmatch(text, -1)
	for _, m := range matches {
		add(curlQuoteRe.ReplaceAllString(m[1], ""))
	}
	// 2) 没有 -H（用户直接贴的裸头）就按行解析
	if len(matches) == 0 {
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(strings.ToLower(line), "curl ") {
				continue
			}
			add(line)
		}
	}
	return out
}

func (a *app) handleParseCurl(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Text string `json:"text"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		writeErr(w, http.StatusBadRequest, errString("把浏览器里「Copy as cURL」的内容贴进来"))
		return
	}
	lines := extractCurlHeaders(req.Text)
	if len(lines) == 0 {
		writeErr(w, http.StatusBadRequest, errString("没找到可用的请求头（试试在浏览器的 Network 面板右键请求 → Copy → Copy as cURL）"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"headers": strings.Join(lines, "\n"),
		"count":   len(lines),
		"lines":   lines,
	})
}
