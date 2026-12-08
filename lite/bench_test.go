package main

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func BenchmarkUnpackPacker(b *testing.B) {
	const dictSize = 512
	words := make([]string, dictSize)
	for i := range words {
		words[i] = "word" + strconv.Itoa(i)
	}
	var payload strings.Builder
	for i := 0; payload.Len() < 200<<10; i++ {
		payload.WriteString(strconv.FormatInt(int64(i%dictSize), 36))
		payload.WriteString(".")
	}
	packed := `eval(function(p,a,c,k,e,d){return p}('` + payload.String() + `',36,512,'` +
		strings.Join(words, "|") + `'.split('|')))`

	b.ReportAllocs()
	b.SetBytes(int64(len(packed)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if unpackPacker(packed) == "" {
			b.Fatal("解包失败")
		}
	}
}

func BenchmarkExtractCandidates(b *testing.B) {
	var html strings.Builder
	html.WriteString("<html><head><title>基准</title></head><body>")
	for i := 0; html.Len() < 8<<20; i++ {
		fmt.Fprintf(&html, `<div class="row"><p>填充内容 %d 用于模拟长页面</p><video src="https://cdn.example.com/v/%d.m3u8"></video></div>`, i, i)
	}
	html.WriteString("</body></html>")
	page := html.String()

	b.ReportAllocs()
	b.SetBytes(int64(len(page)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := extractCandidates(page, "https://site.example.com/p"); len(got) == 0 {
			b.Fatal("没提取到候选")
		}
	}
}

func BenchmarkParseM3U8(b *testing.B) {
	var pl strings.Builder
	pl.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n")
	for i := 0; i < 20000; i++ {
		pl.WriteString("#EXTINF:6.0,\nseg/")
		pl.WriteString(strconv.Itoa(i))
		pl.WriteString(".ts\n")
	}
	pl.WriteString("#EXT-X-ENDLIST\n")
	data := []byte(pl.String())

	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		p, err := parseM3U8(data, "https://cdn.example.com/a/index.m3u8")
		if err != nil || len(p.Segments) != 20000 {
			b.Fatalf("解析失败: %v", err)
		}
	}
}

func BenchmarkSettingsGet(b *testing.B) {
	a := newTestApp(b)
	a.settings.Set(Settings{Concurrency: 8, AutoRemux: true, HeaderRules: map[string]string{
		"a.example": "X-Token: 1", "b.example": "Referer: https://b/", "c.example": "Origin: https://c/",
	}})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if s := a.settings.Get(); s.Concurrency != 8 {
			b.Fatal("读到坏设置")
		}
	}
}

func BenchmarkTaskList200(b *testing.B) {
	a := newTestApp(b)
	m := a.tasks
	m.mu.Lock()
	for i := 0; i < 200; i++ {
		t := newTask(fmt.Sprintf("id%03d", i), "https://example.com/a.mp4", "hls")
		t.Done = int64(i * 1024)
		t.Total = 1 << 20
		m.byID[t.ID] = t
		m.order = append(m.order, t.ID)
	}
	m.mu.Unlock()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := m.list(); len(got) != 200 {
			b.Fatalf("任务数=%d", len(got))
		}
	}
}

func BenchmarkStaticAppJS(b *testing.B) {
	a := newTestApp(b)
	req := httptest.NewRequest("GET", "/app.js", nil)
	b.ReportAllocs()
	b.SetBytes(33691)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		a.handleStatic(w, req)
		if w.Body.Len() == 0 {
			b.Fatal("静态资源为空")
		}
	}
}

func BenchmarkSanitizeName(b *testing.B) {
	name := strings.Repeat("中文名字", 40) + ".mp4"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if out := sanitizeName(name); out == "" {
			b.Fatal("清洗失败")
		}
	}
}

func BenchmarkHLSRoundTrip(b *testing.B) {
	const segCount = 60
	segs := make([][]byte, segCount)
	for i := range segs {
		segs[i] = []byte(strings.Repeat("abcdefgh", 1024)) // 8KB
	}
	var pl strings.Builder
	pl.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n")
	for i := 0; i < segCount; i++ {
		fmt.Fprintf(&pl, "#EXTINF:2.0,\nseg%d.ts\n", i)
	}
	pl.WriteString("#EXT-X-ENDLIST\n")

	srv := httptest.NewServer(localHLSHandler(pl.String(), segs))
	defer srv.Close()

	a := newTestApp(b)
	a.settings.Set(Settings{Concurrency: 8, AutoRemux: false, DeleteSegments: true})

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		t := newTask(fmt.Sprintf("hls%d", i), srv.URL+"/index.m3u8", "hls")
		a.tasks.add(t)
		if err := a.runHLS(context.Background(), t, downloadReq{URL: srv.URL + "/index.m3u8", Name: fmt.Sprintf("bench%d", i)}); err != nil {
			b.Fatalf("HLS 失败: %v", err)
		}
	}
}
