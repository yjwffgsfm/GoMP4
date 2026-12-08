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
	return unpackPackerParts(m[1], m[2], m[3], m[4])
}

func unpackPackerParts(rawPayload, rawBase, rawCount, rawDict string) string {
	payload := jsUnescape(rawPayload)
	base, err := strconv.Atoi(rawBase)
	if err != nil {
		return ""
	}
	count, err := strconv.Atoi(rawCount)
	if err != nil {
		return ""
	}
	if base < 2 || base > 36 || count <= 0 || count > 512 {
		return ""
	}
	dict := strings.Split(jsUnescape(rawDict), "|")
	if len(dict) < count {
		return ""
	}
	// 浏览器是「从大到小逐个全局替换」：字典项里若还含有可被替换的 token，
	// 结果会再变一次。这种少见情况走慢路径，保证与浏览器逐字节一致。
	if dictHasTokens(dict, base, count) {
		return unpackPackerLegacy(payload, base, count, dict)
	}
	return substituteWords(payload, base, count, dict)
}

func dictHasTokens(dict []string, base, count int) bool {
	for _, entry := range dict {
		for i := 0; i < len(entry); {
			if !isWordByte(entry[i]) {
				i++
				continue
			}
			j := i
			for j < len(entry) && isWordByte(entry[j]) {
				j++
			}
			if v, ok := parseToken(entry[i:j], base); ok && v < count {
				return true
			}
			i = j
		}
	}
	return false
}

func isWordByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
}

func parseToken(word string, base int) (int, bool) {
	if word == "" || len(word) > 12 {
		return 0, false
	}
	// packer 的 token 由 toString(base) 生成：全小写、无前导零，也不含 + - _
	if len(word) > 1 && word[0] == '0' {
		return 0, false
	}
	for i := 0; i < len(word); i++ {
		c := word[i]
		if c == '+' || c == '-' || c == '_' || (c >= 'A' && c <= 'Z') {
			return 0, false
		}
	}
	v, err := strconv.ParseInt(word, base, 32)
	if err != nil || v < 0 {
		return 0, false
	}
	return int(v), true
}

// substituteWords 单遍扫描：把整词 token 换成字典项，其余原样输出。
func substituteWords(s string, base, count int, dict []string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if !isWordByte(s[i]) {
			b.WriteByte(s[i])
			i++
			continue
		}
		j := i
		for j < len(s) && isWordByte(s[j]) {
			j++
		}
		word := s[i:j]
		if v, ok := parseToken(word, base); ok && v < count && dict[v] != "" {
			b.WriteString(dict[v])
		} else {
			b.WriteString(word)
		}
		i = j
	}
	return b.String()
}

func unpackPackerLegacy(payload string, base, count int, dict []string) string {
	for i := count - 1; i >= 0; i-- {
		if dict[i] == "" {
			continue
		}
		payload = replaceWord(payload, strconv.FormatInt(int64(i), base), dict[i])
	}
	return payload
}

func replaceWord(s, token, repl string) string {
	if token == "" {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if !isWordByte(s[i]) {
			b.WriteByte(s[i])
			i++
			continue
		}
		j := i
		for j < len(s) && isWordByte(s[j]) {
			j++
		}
		if s[i:j] == token {
			b.WriteString(repl)
		} else {
			b.WriteString(s[i:j])
		}
		i = j
	}
	return b.String()
}
