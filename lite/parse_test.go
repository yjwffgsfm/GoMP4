package main

import (
	"strings"
	"testing"
)

func TestParseM3UMaster(t *testing.T) {
	pl, err := parseM3U8([]byte(`#EXTM3U
#EXT-X-STREAM-INF:BANDWIDTH=800000,RESOLUTION=640x360,CODECS="avc1.4d401e,mp4a.40.2"
low/index.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=2400000,RESOLUTION=1280x720
high/index.m3u8
`), "https://cdn.example.com/a/master.m3u8")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if !pl.Master || len(pl.Variants) != 2 {
		t.Fatalf("master=%v variants=%d", pl.Master, len(pl.Variants))
	}
	if got := pl.Variants[0].URL; got != "https://cdn.example.com/a/low/index.m3u8" {
		t.Fatalf("变体地址=%s", got)
	}
	if pl.Variants[0].Width != 640 || pl.Variants[0].Height != 360 {
		t.Fatalf("分辨率=%dx%d", pl.Variants[0].Width, pl.Variants[0].Height)
	}
	if best := pl.bestVariant(); best.Bandwidth != 2400000 {
		t.Fatalf("最高码率=%d", best.Bandwidth)
	}
}

func TestParseM3UMedia(t *testing.T) {
	pl, err := parseM3U8([]byte(`#EXTM3U
#EXT-X-TARGETDURATION:6
#EXT-X-MEDIA-SEQUENCE:7
#EXT-X-KEY:METHOD=AES-128,URI="key.bin",IV=0x00000000000000000000000000000001
#EXTINF:6.0,
seg0.ts
#EXT-X-BYTERANGE:1024@2048
#EXTINF:6.0,
seg1.ts
#EXT-X-ENDLIST
`), "https://cdn.example.com/v/index.m3u8")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if pl.Master || len(pl.Segments) != 2 || !pl.EndList {
		t.Fatalf("master=%v segs=%d end=%v", pl.Master, len(pl.Segments), pl.EndList)
	}
	if pl.SeqStart != 7 {
		t.Fatalf("媒体序号=%d", pl.SeqStart)
	}
	if pl.Segments[0].Key == nil || pl.Segments[0].Key.URI != "https://cdn.example.com/v/key.bin" {
		t.Fatalf("密钥地址=%+v", pl.Segments[0].Key)
	}
	if len(pl.Segments[0].Key.IV) != 16 {
		t.Fatalf("IV 长度=%d", len(pl.Segments[0].Key.IV))
	}
	if r := pl.Segments[1].Range; r == nil || r.Offset != 2048 || r.Length != 1024 {
		t.Fatalf("BYTERANGE=%+v", r)
	}
	if pl.Segments[1].Key == nil {
		t.Fatal("KEY 应当延续到后续分片")
	}
}

func TestParseM3U8FMP4AndDRM(t *testing.T) {
	pl, err := parseM3U8([]byte(`#EXTM3U
#EXT-X-MAP:URI="init.mp4"
#EXTINF:4,
s1.m4s
#EXT-X-ENDLIST
`), "https://cdn.example.com/v/index.m3u8")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if pl.Init == nil || pl.Init.URL != "https://cdn.example.com/v/init.mp4" {
		t.Fatalf("MAP=%+v", pl.Init)
	}
	if !pl.isFMP4() {
		t.Fatal("m4s 应识别为 fMP4")
	}

	drm, _ := parseM3U8([]byte(`#EXTM3U
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://k"
#EXTINF:4,
s1.ts
`), "https://cdn.example.com/v/index.m3u8")
	if drm == nil || drm.DRM == "" {
		t.Fatal("SAMPLE-AES 应标记 DRM")
	}
}

func TestEmptyM3U8(t *testing.T) {
	if _, err := parseM3U8([]byte("#EXTM3U\n#EXT-X-ENDLIST\n"), "https://x/y.m3u8"); err == nil {
		t.Fatal("空清单应报错")
	}
}

func TestParseMPD(t *testing.T) {
	info := parseMPD([]byte(`<?xml version="1.0"?>
<MPD mediaPresentationDuration="PT1M30S">
  <Period><AdaptationSet mimeType="video/mp4">
    <Representation id="v1" bandwidth="900000" width="1280" height="720" codecs="avc1.4d401f"/>
    <Representation id="v2" bandwidth="2200000" width="1920" height="1080" codecs="hvc1.1.6.L120"/>
    <ContentProtection schemeIdUri="urn:mpeg:dash:mp4protection:2011"/>
  </AdaptationSet></Period>
</MPD>`))
	if len(info.Reps) != 2 {
		t.Fatalf("档位数=%d", len(info.Reps))
	}
	if info.Reps[1].Width != 1920 || info.Reps[1].Bandwidth != 2200000 {
		t.Fatalf("第二档=%+v", info.Reps[1])
	}
	if info.DRM == "" {
		t.Fatal("ContentProtection 应标记 DRM")
	}
	if info.Duration != "PT1M30S" {
		t.Fatalf("时长=%s", info.Duration)
	}
}

func TestUnpackPacker(t *testing.T) {
	// eval(function(p,a,c,k,e,d){...}('0.1.2',3,3,'a|b|c'.split('|')))
	packed := `eval(function(p,a,c,k,e,d){e=function(c){return c};if(!''.replace(/^/,String)){while(c--){d[c]=k[c]||c}k=[function(e){return d[e]}];e=function(){return'\w+'};c=1};while(c--){if(k[c]){p=p.replace(new RegExp('\b'+e(c)+'\b','g'),k[c])}}return p}('2 0 1',3,3,'hello|world|url'.split('|'),0,{}))`
	got := unpackPacker(packed)
	if got != "url hello world" {
		t.Fatalf("解包结果=%q", got)
	}
	if unpackPacker("plain js") != "" {
		t.Fatal("非 packer 内容应返回空串")
	}
}

func TestExtractCandidates(t *testing.T) {
	html := `<html><head><title>演示 &amp; 测试</title>
<meta property="og:video" content="https://cdn.example.com/a.mp4">
</head><body>
<video src="/media/b.m3u8"></video>
<iframe src="https://player.example.com/embed/1"></iframe>
<script>var u = "https://cdn.example.com/c.mp4?token=1";</script>
<a href="javascript:void(0)">x</a>
<img src="data:image/png;base64,AAA">
</body></html>`
	if title := extractTitle(html); title != "演示 & 测试" {
		t.Fatalf("标题=%q", title)
	}
	cands := extractCandidates(html, "https://site.example.com/page")
	want := map[string]bool{
		"https://cdn.example.com/a.mp4":         false,
		"https://site.example.com/media/b.m3u8": false,
		"https://cdn.example.com/c.mp4?token=1": false,
	}
	for _, c := range cands {
		if _, ok := want[c.URL]; ok {
			want[c.URL] = true
		}
		if strings.HasPrefix(c.URL, "javascript:") || strings.HasPrefix(c.URL, "data:") {
			t.Fatalf("危险 scheme 混进来了: %s", c.URL)
		}
	}
	for u, seen := range want {
		if !seen {
			t.Fatalf("漏了候选 %s（实际 %+v）", u, cands)
		}
	}
	iframes := extractIframes(html, "https://site.example.com/page", 5)
	if len(iframes) != 1 || iframes[0] != "https://player.example.com/embed/1" {
		t.Fatalf("iframe=%v", iframes)
	}
}

func TestClassifyKind(t *testing.T) {
	cases := []struct{ url, ctype, want string }{
		{"https://x/a.m3u8", "", "hls"},
		{"https://x/a", "application/vnd.apple.mpegurl", "hls"},
		{"https://x/a.mpd", "", "dash"},
		{"https://x/a.mp4", "", "video"},
		{"https://x/a", "video/webm", "video"},
		{"https://x/a.m4a", "", "audio"},
		{"https://x/a", "application/json", "other"},
	}
	for _, c := range cases {
		if got := classifyKind(c.url, c.ctype); got != c.want {
			t.Errorf("classifyKind(%q,%q)=%s want %s", c.url, c.ctype, got, c.want)
		}
	}
	if kindRank("hls") >= kindRank("video") {
		t.Fatal("hls 应排在 video 前面")
	}
}

func TestQualityDir(t *testing.T) {
	if got := qualityDir("https://x/1080p/index.m3u8"); got != "1080p" {
		t.Fatalf("取到 %q", got)
	}
	if got := qualityDir("https://x/a/index.m3u8"); got != "" {
		t.Fatalf("不该识别成清晰度: %q", got)
	}
}

func TestSanitizeName(t *testing.T) {
	got := sanitizeName(`  ../a/b:c*d?e"f<g>h|i  `)
	if strings.ContainsAny(got, `/\:*?"<>|`) {
		t.Fatalf("非法字符没清掉: %q", got)
	}
	if strings.HasPrefix(got, ".") {
		t.Fatalf("不应以点开头: %q", got)
	}
	long := sanitizeName(strings.Repeat("中", 300) + ".mp4")
	if len([]byte(long)) > 200 {
		t.Fatalf("长文件名超字节上限: %d", len([]byte(long)))
	}
	if !strings.HasSuffix(long, ".mp4") {
		t.Fatalf("扩展名丢了: %q", long)
	}
	if sanitizeName("   ") == "" {
		t.Fatal("空名要兜底")
	}
}

func TestNormalizeCookie(t *testing.T) {
	if got := normalizeCookie(" Cookie: a=1\r\n"); got != "a=1" {
		t.Fatalf("取到 %q", got)
	}
	if got := normalizeCookie("0123456789abcdef"); got != "SESSDATA=0123456789abcdef" {
		t.Fatalf("裸 SESSDATA 没补键名: %q", got)
	}
	if got := normalizeCookie(""); got != "" {
		t.Fatalf("空串=%q", got)
	}
}

func TestHeaderHelpers(t *testing.T) {
	raw := "Referer: https://a/\nOrigin: https://a\nCache-Control: no-cache\nX-Token: abc\n#注释\n坏行"
	cleaned := filterHeaderText(raw)
	if strings.Contains(cleaned, "Cache-Control") {
		t.Fatalf("噪音头没过滤: %q", cleaned)
	}
	if strings.Contains(cleaned, "坏行") {
		t.Fatalf("坏行没丢: %q", cleaned)
	}
	stripped := stripRefererRule(raw)
	if strings.Contains(strings.ToLower(stripped), "referer") {
		t.Fatalf("referer 没去掉: %q", stripped)
	}
	if !strings.Contains(stripped, "X-Token: abc") {
		t.Fatalf("其它头被误删: %q", stripped)
	}
	headers := parseHeaderLines(raw)
	if headers["X-Token"] != "abc" || headers["Origin"] != "https://a" {
		t.Fatalf("解析结果=%v", headers)
	}
	curl := extractCurlHeaders("curl 'https://x' -H 'Referer: https://a/' -H 'Accept: */*' -H 'X-Token: abc'")
	joined := strings.Join(curl, "|")
	if !strings.Contains(joined, "Referer: https://a/") || !strings.Contains(joined, "X-Token: abc") {
		t.Fatalf("cURL 提取=%v", curl)
	}
	if strings.Contains(joined, "Accept:") {
		t.Fatalf("Accept 不该保留: %v", curl)
	}
}

func TestNameFromDisposition(t *testing.T) {
	cases := map[string]string{
		`attachment; filename="电影.mp4"`:                       "电影.mp4",
		`attachment; filename*=UTF-8''%E7%94%B5%E5%BD%B1.mp4`: "电影.mp4",
		``: "",
	}
	for in, want := range cases {
		if got := nameFromDisposition(in); got != want {
			t.Errorf("nameFromDisposition(%q)=%q want %q", in, got, want)
		}
	}
}

func TestMaskCookie(t *testing.T) {
	got := maskCookie("SESSDATA=abcdefghijklmn; bili_jct=123456789abcdef")
	if strings.Contains(got, "abcdefghijklmn") || strings.Contains(got, "123456789abcdef") {
		t.Fatalf("凭据没打码: %q", got)
	}
	if !strings.Contains(got, "SESSDATA=") {
		t.Fatalf("键名应保留: %q", got)
	}
}

func TestResolveURL(t *testing.T) {
	cases := []struct{ base, ref, want string }{
		{"https://a/x/y.m3u8", "../z/a.ts", "https://a/z/a.ts"},
		{"https://a/x/", "//cdn.example.com/a.ts", "https://cdn.example.com/a.ts"},
		{"https://a/x/", "javascript:alert(1)", ""},
		{"https://a/x/", "", ""},
	}
	for _, c := range cases {
		if got := resolveURL(c.base, c.ref); got != c.want {
			t.Errorf("resolveURL(%q,%q)=%q want %q", c.base, c.ref, got, c.want)
		}
	}
}
