package main

import (
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type hlsKey struct {
	Method string
	URI    string
	IV     []byte
}

type byteRange struct {
	Length int64
	Offset int64
}

type hlsSeg struct {
	URL   string
	Seq   int
	Range *byteRange
	Key   *hlsKey
	Dur   float64
}

type hlsVariant struct {
	URL       string
	Bandwidth int
	Width     int
	Height    int
	Codecs    string
}

type hlsPlaylist struct {
	Master   bool
	Variants []hlsVariant
	Segments []hlsSeg
	Init     *hlsSeg
	EndList  bool
	DRM      string
	SeqStart int
}

var attrRe = regexp.MustCompile(`([A-Za-z0-9-]+)\s*=\s*("[^"]*"|[^,]*)`)

func parseAttrs(s string) map[string]string {
	out := map[string]string{}
	for _, m := range attrRe.FindAllStringSubmatch(s, -1) {
		out[strings.ToUpper(m[1])] = strings.Trim(m[2], `"`)
	}
	return out
}

func parseRes(r string) (int, int) {
	parts := strings.SplitN(strings.ToLower(r), "x", 2)
	if len(parts) != 2 {
		return 0, 0
	}
	return parseIntSafe(parts[0]), parseIntSafe(parts[1])
}

func parseIV(v string) []byte {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(strings.TrimPrefix(v, "0x"), "0X")
	if len(v)%2 == 1 {
		v = "0" + v
	}
	b, err := hex.DecodeString(v)
	if err != nil {
		return nil
	}
	return b
}

func parseByteRange(val string, lastEnd *int64) *byteRange {
	val = strings.TrimSpace(val)
	br := &byteRange{}
	if i := strings.IndexByte(val, '@'); i >= 0 {
		br.Length = int64(parseIntSafe(val[:i]))
		br.Offset = int64(parseIntSafe(val[i+1:]))
	} else {
		br.Length = int64(parseIntSafe(val))
		if lastEnd != nil {
			br.Offset = *lastEnd
		}
	}
	if lastEnd != nil {
		*lastEnd = br.Offset + br.Length
	}
	return br
}

// parseM3U8 解析 master / media 播放列表。
func parseM3U8(data []byte, baseURL string) (*hlsPlaylist, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("播放列表地址无效：%v", err)
	}
	resolve := func(ref string) string {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			return ""
		}
		// 绝对地址占绝大多数：直接返回，省掉每行一次 url.Parse。
		if isPlainAbsURL(ref) {
			return ref
		}
		// 同目录的纯相对名（seg001.ts）也走拼接快路径；带 .. / ./ / ? / # 的仍交给标准库清洗。
		if isSimpleRelPath(ref) {
			dir := base.Path
			if i := strings.LastIndexByte(dir, '/'); i >= 0 {
				dir = dir[:i+1]
			} else {
				dir = "/"
			}
			return base.Scheme + "://" + base.Host + dir + ref
		}
		r, err := url.Parse(ref)
		if err != nil {
			return ""
		}
		return base.ResolveReference(r).String()
	}

	pl := &hlsPlaylist{}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")

	var pendVariant hlsVariant
	hasVariant := false
	var pendRange *byteRange
	var pendKey *hlsKey
	pendDur := 0.0
	var lastRangeEnd int64
	seq := 0

	for len(text) > 0 {
		var raw string
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			raw, text = text[:i], text[i+1:]
		} else {
			raw, text = text, ""
		}
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			tag := line
			val := ""
			if i := strings.IndexByte(line, ':'); i >= 0 {
				tag = line[:i]
				val = line[i+1:]
			}
			switch strings.ToUpper(tag) {
			case "#EXT-X-STREAM-INF":
				a := parseAttrs(val)
				pendVariant = hlsVariant{Bandwidth: parseIntSafe(a["BANDWIDTH"]), Codecs: a["CODECS"]}
				if r := a["RESOLUTION"]; r != "" {
					pendVariant.Width, pendVariant.Height = parseRes(r)
				}
				hasVariant = true
			case "#EXT-X-MEDIA-SEQUENCE":
				pl.SeqStart = parseIntSafe(val)
			case "#EXT-X-KEY":
				a := parseAttrs(val)
				method := a["METHOD"]
				k := &hlsKey{Method: method, URI: resolve(a["URI"])}
				if iv := a["IV"]; iv != "" {
					k.IV = parseIV(iv)
				}
				if strings.EqualFold(method, "SAMPLE-AES") || strings.HasPrefix(strings.ToLower(k.URI), "skd://") {
					pl.DRM = "受 DRM 保护"
				}
				if strings.EqualFold(method, "NONE") {
					k = nil
				}
				pendKey = k
			case "#EXT-X-BYTERANGE":
				pendRange = parseByteRange(val, &lastRangeEnd)
			case "#EXT-X-MAP":
				a := parseAttrs(val)
				m := &hlsSeg{URL: resolve(a["URI"]), Key: pendKey}
				if br := a["BYTERANGE"]; br != "" {
					m.Range = parseByteRange(br, nil)
				}
				pl.Init = m
			case "#EXTINF":
				d := val
				if i := strings.IndexByte(d, ','); i >= 0 {
					d = d[:i]
				}
				pendDur, _ = strconv.ParseFloat(strings.TrimSpace(d), 64)
			case "#EXT-X-SESSION-KEY":
				a := parseAttrs(val)
				if strings.EqualFold(a["METHOD"], "SAMPLE-AES") {
					pl.DRM = "受 DRM 保护"
				}
			case "#EXT-X-ENDLIST":
				pl.EndList = true
			}
			continue
		}

		// 非注释行：master 的变体地址，或媒体分片地址
		if hasVariant {
			pendVariant.URL = resolve(line)
			if pendVariant.URL != "" {
				pl.Variants = append(pl.Variants, pendVariant)
			}
			hasVariant = false
			pendVariant = hlsVariant{}
			continue
		}
		u := resolve(line)
		if u == "" {
			continue
		}
		pl.Segments = append(pl.Segments, hlsSeg{URL: u, Seq: seq, Range: pendRange, Key: pendKey, Dur: pendDur})
		seq++
		pendRange = nil
		pendDur = 0
	}

	pl.Master = len(pl.Variants) > 0
	if !pl.Master && len(pl.Segments) == 0 {
		return pl, fmt.Errorf("播放列表里没有可下载的分片")
	}
	return pl, nil
}

// bestVariant 返回带宽最高的变体。
func (pl *hlsPlaylist) bestVariant() hlsVariant {
	best := hlsVariant{}
	for _, v := range pl.Variants {
		if v.Bandwidth > best.Bandwidth {
			best = v
		}
	}
	return best
}

func (pl *hlsPlaylist) isFMP4() bool {
	if pl.Init != nil {
		return true
	}
	for _, s := range pl.Segments {
		switch lowerExt(s.URL) {
		case "m4s", "mp4", "cmfv", "cmfa", "m4v":
			return true
		}
	}
	return false
}

// ---- DASH ----

type mpdRep struct {
	ID        string
	Bandwidth int
	Width     int
	Height    int
	Codecs    string
	MimeType  string
}

type mpdInfo struct {
	Reps     []mpdRep
	DRM      string
	Duration string
}

var (
	repTagRe      = regexp.MustCompile(`(?is)<Representation\b([^>]*)>`)
	attrMapRe     = regexp.MustCompile(`([A-Za-z0-9:_-]+)\s*=\s*"([^"]*)"`)
	mpdDurationRe = regexp.MustCompile(`(?is)mediaPresentationDuration\s*=\s*"([^"]*)"`)
)

// parseMPD 只做展示用的轻量解析：列出各档位并识别 DRM。
func parseMPD(data []byte) *mpdInfo {
	text := string(data)
	info := &mpdInfo{}
	if strings.Contains(strings.ToLower(text), "urn:mpeg:dash:mp4protection") ||
		strings.Contains(strings.ToLower(text), "widevine") ||
		strings.Contains(strings.ToLower(text), "playready") {
		info.DRM = "受 DRM 保护"
	}
	if m := mpdDurationRe.FindStringSubmatch(text); len(m) == 2 {
		info.Duration = m[1]
	}
	for _, m := range repTagRe.FindAllStringSubmatch(text, -1) {
		attrs := map[string]string{}
		for _, a := range attrMapRe.FindAllStringSubmatch(m[1], -1) {
			attrs[a[1]] = a[2]
		}
		rep := mpdRep{
			ID:        attrs["id"],
			Bandwidth: parseIntSafe(attrs["bandwidth"]),
			Width:     parseIntSafe(attrs["width"]),
			Height:    parseIntSafe(attrs["height"]),
			Codecs:    attrs["codecs"],
			MimeType:  attrs["mimeType"],
		}
		info.Reps = append(info.Reps, rep)
	}
	return info
}
