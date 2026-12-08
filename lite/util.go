package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// normalizeCookie 把用户粘进来的 Cookie 整理成合法形式：
//   - 去掉开头的 "Cookie:"、首尾空白和换行（从请求头复制时常带）
//   - 只有一串没有等号的值时，默认当成 SESSDATA 的值补上名字
func normalizeCookie(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	if len(s) > 7 && strings.EqualFold(s[:7], "cookie:") {
		s = strings.TrimSpace(s[7:])
	}
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "=") && !strings.ContainsAny(s, " ;") && len(s) >= 8 {
		return "SESSDATA=" + s
	}
	return s
}

// child 生成一个继承鉴权信息与代理设置的子请求参数（用于分片、播放列表等二次请求）。
func (o reqOpts) child() reqOpts {
	return reqOpts{
		Cookie: o.Cookie, Referer: o.Referer, UA: o.UA,
		Headers: o.Headers, Proxy: o.Proxy,
	}
}

// splitHeaderLine 把一行「键: 值」拆开；空行、注释、缺键或缺值都返回 false。
func splitHeaderLine(line string) (key, val string, ok bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}
	i := strings.IndexByte(line, ':')
	if i <= 0 {
		return "", "", false
	}
	key = strings.TrimSpace(line[:i])
	val = strings.TrimSpace(line[i+1:])
	if key == "" || val == "" || strings.ContainsAny(key, " \t\r") {
		return "", "", false
	}
	return key, val, true
}

// parseHeaderLines 把「一行一个 Header」的文本解析成键值对，忽略空行和 # 注释。
func parseHeaderLines(raw string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		if key, val, ok := splitHeaderLine(line); ok {
			out[key] = val
		}
	}
	return out
}

func withMax(o reqOpts, n int64) reqOpts {
	o.MaxBytes = n
	return o
}

func hostOf(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil {
		return normalizeHost(u.Hostname())
	}
	return ""
}

// tempKey 用「地址+档位」算一个稳定的临时目录名，保证重试能复用已下分片。
func tempKey(rawURL, variant string) string {
	sum := sha256.Sum256([]byte(rawURL + "|" + variant))
	return "h" + hex.EncodeToString(sum[:8])
}

// pruneTempDirs 清掉很久没动过的临时分片目录（默认 7 天），避免残留占盘。
func pruneTempDirs(root string, older time.Duration) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	cut := time.Now().Add(-older)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cut) {
			os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}

func parseInt64(s string) (int64, error) { return strconv.ParseInt(strings.TrimSpace(s), 10, 64) }

func parseIntSafe(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}

// resolveURL 把相对 / 协议相对地址补成绝对地址。
func resolveURL(base, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	b, err := url.Parse(base)
	if err != nil {
		return ref
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	abs := b.ResolveReference(r)
	if abs.Scheme != "http" && abs.Scheme != "https" {
		return ""
	}
	return abs.String()
}

// isPlainAbsURL 判断一个地址是不是「已经是干净的绝对 http(s) 地址」，
// 是的话解析播放列表时可以直接用，不必再走 url.Parse。
func isPlainAbsURL(s string) bool {
	if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c <= ' ', c == '"', c == '\'', c == '<', c == '>', c == '\\', c == '`':
			return false
		}
	}
	return true
}

// isSimpleRelPath 判断是不是「同目录文件名」：无 scheme、无 //、无 ..、无 ?#。
// 这类地址可以直接拼到 base 目录后面，省掉 url.Parse + ResolveReference。
func isSimpleRelPath(s string) bool {
	if s == "" || s[0] == '/' || s[0] == '.' {
		return false
	}
	if strings.ContainsAny(s, "?#") || strings.Contains(s, "..") || strings.Contains(s, "//") {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c <= ' ', c == ':', c == '"', c == '\'', c == '<', c == '>', c == '\\', c == '`':
			return false
		}
	}
	return true
}

func stripFragment(s string) string {
	if i := strings.IndexByte(s, '#'); i >= 0 {
		return s[:i]
	}
	return s
}

// nameFromURL 取地址最后一段作为文件名。
func nameFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	base := path.Base(u.Path)
	if base == "/" || base == "." || base == "" {
		return ""
	}
	if i := strings.IndexByte(base, '?'); i >= 0 {
		base = base[:i]
	}
	return base
}

func badNameRune(r rune) bool {
	switch r {
	case '/', '\\', ':', '*', '?', '"', '<', '>', '|', 0:
		return true
	}
	return false
}

// sanitizeName 去掉非法字符、控制字符，限长 140 字且 UTF-8 字节数不超 200（含扩展名）。
func sanitizeName(name string) string {
	name = strings.TrimSpace(name)
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		if badNameRune(r) || unicode.IsControl(r) {
			b.WriteRune('_')
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	out = strings.Trim(out, ".")
	if out == "" {
		out = "media-" + time.Now().Format("20060102-150405")
	}
	// 文件名限制：ext4 单文件名上限 255 字节，中文一个字 3 字节，这里留余量到 200。
	ext := path.Ext(out)
	stem := strings.TrimSuffix(out, ext)
	var sb strings.Builder
	sb.Grow(len(stem))
	runes, size := 0, len(ext)
	for _, r := range stem {
		if runes >= 140 {
			break
		}
		w := utf8.RuneLen(r)
		if w < 0 {
			w = 1
		}
		if size+w > 200 {
			break
		}
		sb.WriteRune(r)
		runes++
		size += w
	}
	out = strings.TrimSpace(sb.String()) + ext
	if out == "" || out == ext {
		out = "media-" + time.Now().Format("20060102-150405") + ext
	}
	return out
}

// splitExt 拆出主名与扩展名（扩展名含点）。
func splitExt(name string) (string, string) {
	ext := path.Ext(name)
	if ext == "" || len(ext) > 8 {
		return name, ""
	}
	return strings.TrimSuffix(name, ext), ext
}

func stripQuery(raw string) string {
	if i := strings.IndexByte(raw, '?'); i >= 0 {
		return raw[:i]
	}
	return raw
}

func lowerExt(raw string) string {
	p := stripQuery(stripFragment(raw))
	ext := strings.ToLower(path.Ext(p))
	return strings.TrimPrefix(ext, ".")
}

// nameFromDisposition 解析 Content-Disposition 里的文件名。
func nameFromDisposition(cd string) string {
	if cd == "" {
		return ""
	}
	parts := strings.Split(cd, ";")
	for _, p := range parts {
		p = strings.TrimSpace(p)
		low := strings.ToLower(p)
		if strings.HasPrefix(low, "filename*=") {
			v := p[len("filename*="):]
			if i := strings.Index(v, "''"); i >= 0 {
				v = v[i+2:]
			}
			if dec, err := url.QueryUnescape(v); err == nil {
				return strings.Trim(dec, "\"")
			}
		}
	}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if strings.HasPrefix(strings.ToLower(p), "filename=") {
			v := strings.Trim(p[len("filename="):], "\"")
			if v != "" {
				return v
			}
		}
	}
	return ""
}
