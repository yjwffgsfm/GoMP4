package main

import (
	"regexp"
	"strconv"
	"strings"
)

// 不少站点用 Dean Edwards 的 JS packer 藏播放地址：
//
//	eval(function(p,a,c,k,e,d){...}('payload',base,count,'dict'.split('|')))
//
// 这里按同样的规则把字典替换回去，露出真实地址。空字典项按原样保留（和浏览器一致）。
var packerRe = regexp.MustCompile(`\}\s*\(\s*'((?:[^'\\]|\\.)*)'\s*,\s*(\d+)\s*,\s*(\d+)\s*,\s*'((?:[^'\\]|\\.)*)'\s*\.\s*split\('\|'\)`)

func jsUnescape(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// unpackPacker 解出被 packer 混淆的明文；解不出来返回空串。
func unpackPacker(text string) string {
	m := packerRe.FindStringSubmatch(text)
	if len(m) != 5 {
		return ""
	}
	payload := jsUnescape(m[1])
	base, err := strconv.Atoi(m[2])
	if err != nil {
		return ""
	}
	count, err := strconv.Atoi(m[3])
	if err != nil {
		return ""
	}
	if base < 2 || base > 36 || count <= 0 || count > 512 {
		return ""
	}
	dict := strings.Split(jsUnescape(m[4]), "|")
	if len(dict) < count {
		return ""
	}
	for i := count - 1; i >= 0; i-- {
		if dict[i] == "" {
			continue
		}
		token := strconv.FormatInt(int64(i), base)
		re, err := regexp.Compile(`\b` + regexp.QuoteMeta(token) + `\b`)
		if err != nil {
			continue
		}
		payload = re.ReplaceAllString(payload, dict[i])
	}
	return payload
}
