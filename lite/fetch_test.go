package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunDirectResume(t *testing.T) {
	body := bytes.Repeat([]byte("0123456789abcdef"), 12) // 192 字节
	srv := rangeServer(t, body, false)
	a := newTestApp(t)

	dir, _ := a.downloadDir("")
	part := filepath.Join(dir, "f.mp4.part")
	if err := os.WriteFile(part, body[:80], 0o644); err != nil {
		t.Fatal(err)
	}

	tsk := newTask("d1", srv.URL+"/f.mp4", "file")
	a.tasks.add(tsk)
	if err := a.runDirect(context.Background(), tsk, downloadReq{URL: srv.URL + "/f.mp4", Name: "f.mp4"}); err != nil {
		t.Fatalf("直链续传失败: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "f.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, body) {
		t.Fatalf("续传内容不一致: got %d bytes", len(data))
	}
	if snap := tsk.snapshot(); snap.Done != int64(len(body)) || snap.Total != int64(len(body)) {
		t.Fatalf("进度=%d/%d", snap.Done, snap.Total)
	}
}

func TestRunDirectServerIgnoresRange(t *testing.T) {
	body := bytes.Repeat([]byte("abcdefgh"), 40)
	srv := rangeServer(t, body, true)
	a := newTestApp(t)

	dir, _ := a.downloadDir("")
	if err := os.WriteFile(filepath.Join(dir, "g.mp4.part"), body[:100], 0o644); err != nil {
		t.Fatal(err)
	}
	tsk := newTask("d2", srv.URL+"/g.mp4", "file")
	a.tasks.add(tsk)
	if err := a.runDirect(context.Background(), tsk, downloadReq{URL: srv.URL + "/g.mp4", Name: "g.mp4"}); err != nil {
		t.Fatalf("直链下载失败: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "g.mp4"))
	if !bytes.Equal(data, body) {
		t.Fatalf("服务端忽略 Range 时应整份重写，got %d bytes", len(data))
	}
}

func hlsFixture(t *testing.T, key []byte, segs [][]byte) (*httptest.Server, []byte) {
	t.Helper()
	var playlist strings.Builder
	playlist.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n")
	var want bytes.Buffer
	for i, raw := range segs {
		want.Write(raw)
		if i == 0 {
			playlist.WriteString("#EXTINF:4.0,\nseg0.ts\n")
			continue
		}
		playlist.WriteString(`#EXT-X-KEY:METHOD=AES-128,URI="key.bin"` + "\n")
		playlist.WriteString("#EXTINF:4.0,\nseg" + string(rune('0'+i)) + ".ts\n")
	}
	playlist.WriteString("#EXT-X-ENDLIST\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/index.m3u8":
			_, _ = w.Write([]byte(playlist.String()))
		case r.URL.Path == "/key.bin":
			_, _ = w.Write(key)
		case strings.HasPrefix(r.URL.Path, "/seg"):
			idx := int(r.URL.Path[len("/seg")] - '0')
			payload := segs[idx]
			if idx > 0 {
				payload = encryptTestAES(t, payload, key, idx)
			}
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, want.Bytes()
}

func encryptTestAES(t *testing.T, plain, key []byte, seq int) []byte {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	plain = append(append([]byte{}, plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	iv := make([]byte, aes.BlockSize)
	binary.BigEndian.PutUint64(iv[8:], uint64(seq))
	out := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, plain)
	return out
}

func TestRunHLSWithAES(t *testing.T) {
	key := []byte("0123456789abcdef")
	segs := [][]byte{[]byte("first-segment-plain"), []byte("second-segment-encrypted-payload")}
	srv, want := hlsFixture(t, key, segs)

	a := newTestApp(t)
	tsk := newTask("h1", srv.URL+"/index.m3u8", "hls")
	a.tasks.add(tsk)
	if err := a.runHLS(context.Background(), tsk, downloadReq{URL: srv.URL + "/index.m3u8", Name: "demo"}); err != nil {
		t.Fatalf("HLS 下载失败: %v", err)
	}
	dir, _ := a.downloadDir("")
	data, err := os.ReadFile(filepath.Join(dir, "demo.ts"))
	if err != nil {
		t.Fatalf("成品不存在: %v", err)
	}
	if !bytes.Equal(data, want) {
		t.Fatalf("拼接内容不一致: got %q want %q", data, want)
	}
	if snap := tsk.snapshot(); snap.SegTotal != 2 || snap.SegDone != 2 {
		t.Fatalf("分片进度=%d/%d", snap.SegDone, snap.SegTotal)
	}
	if _, err := os.Stat(filepath.Join(a.dataDir, "tmp", tempKey(srv.URL+"/index.m3u8", ""))); !os.IsNotExist(err) {
		t.Fatalf("成功后应清理分片目录: %v", err)
	}
}

func TestRunHLSSkipsExistingSegments(t *testing.T) {
	key := []byte("fedcba9876543210")
	segs := [][]byte{[]byte("alpha"), []byte("beta")}
	srv, want := hlsFixture(t, key, segs)

	a := newTestApp(t)
	a.settings.Set(Settings{Concurrency: 4, AutoRemux: false, DeleteSegments: false})
	tsk := newTask("h2", srv.URL+"/index.m3u8", "hls")
	a.tasks.add(tsk)
	if err := a.runHLS(context.Background(), tsk, downloadReq{URL: srv.URL + "/index.m3u8", Name: "keep"}); err != nil {
		t.Fatalf("第一次下载失败: %v", err)
	}
	tmp := filepath.Join(a.dataDir, "tmp", tempKey(srv.URL+"/index.m3u8", ""))
	fi1, err := os.Stat(filepath.Join(tmp, "00000001.bin"))
	if err != nil {
		t.Fatalf("分片没保留: %v", err)
	}

	tsk2 := newTask("h3", srv.URL+"/index.m3u8", "hls")
	a.tasks.add(tsk2)
	if err := a.runHLS(context.Background(), tsk2, downloadReq{URL: srv.URL + "/index.m3u8", Name: "keep2"}); err != nil {
		t.Fatalf("第二次下载失败: %v", err)
	}
	fi2, _ := os.Stat(filepath.Join(tmp, "00000001.bin"))
	if fi2 == nil || !fi1.ModTime().Equal(fi2.ModTime()) {
		t.Fatal("已存在分片不应重新下载")
	}
	dir, _ := a.downloadDir("")
	data, _ := os.ReadFile(filepath.Join(dir, "keep2.ts"))
	if !bytes.Equal(data, want) {
		t.Fatalf("跳过分片后拼接内容不对: %q", data)
	}
}

func TestRunDirectParallel(t *testing.T) {
	const size = 20 << 20
	body := make([]byte, size)
	for i := range body {
		body[i] = byte(i * 7)
	}
	srv := rangeServer(t, body, false)
	a := newTestApp(t)
	a.directConns = 4

	tsk := newTask("dp", srv.URL+"/big.mp4", "file")
	a.tasks.add(tsk)
	if err := a.runDirect(context.Background(), tsk, downloadReq{URL: srv.URL + "/big.mp4", Name: "big.mp4"}); err != nil {
		t.Fatalf("多连接下载失败: %v", err)
	}
	dir, _ := a.downloadDir("")
	data, err := os.ReadFile(filepath.Join(dir, "big.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, body) {
		t.Fatalf("多连接下载内容不一致: %d 字节", len(data))
	}
	if snap := tsk.snapshot(); snap.Done != size || snap.Total != size {
		t.Fatalf("进度=%d/%d", snap.Done, snap.Total)
	}
	if _, err := os.Stat(filepath.Join(a.dataDir, "tmp", "direct-dp")); !os.IsNotExist(err) {
		t.Fatal("完成后应清理分块目录")
	}
}

func TestRunDirectParallelResumesChunks(t *testing.T) {
	const size = 20 << 20
	body := make([]byte, size)
	for i := range body {
		body[i] = byte(i%251 + 1)
	}
	srv := rangeServer(t, body, false)
	a := newTestApp(t)
	a.directConns = 4

	// 预置第一块的前 4096 字节，模拟上次下到一半
	chunkDir := filepath.Join(a.dataDir, "tmp", "direct-dr")
	if err := os.MkdirAll(chunkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chunkDir, "000000.part"), body[:4096], 0o644); err != nil {
		t.Fatal(err)
	}

	tsk := newTask("dr", srv.URL+"/r.mp4", "file")
	a.tasks.add(tsk)
	if err := a.runDirect(context.Background(), tsk, downloadReq{URL: srv.URL + "/r.mp4", Name: "r.mp4"}); err != nil {
		t.Fatalf("续传失败: %v", err)
	}
	dir, _ := a.downloadDir("")
	data, _ := os.ReadFile(filepath.Join(dir, "r.mp4"))
	if !bytes.Equal(data, body) {
		t.Fatal("分块续传内容不一致")
	}
}

func TestFetcherRejectsPrivateTarget(t *testing.T) {
	a := newTestApp(t)
	a.fetcher = newFetcher(false, false, "", "", a.doh, a.hosts)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(srv.Close)
	if _, _, err := a.fetcher.do(context.Background(), srv.URL, reqOpts{}); err == nil {
		t.Fatal("未放行内网时应当拒绝 127.0.0.1")
	}
}

func TestLockedHeadersCannotBeOverridden(t *testing.T) {
	var gotHost, gotRange string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		gotRange = r.Header.Get("Range")
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)
	a := newTestApp(t)
	_, _, err := a.fetcher.do(context.Background(), srv.URL, reqOpts{
		Headers: map[string]string{"Host": "evil.example", "Range": "bytes=0-9"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(gotHost, "evil.example") {
		t.Fatalf("Host 被覆盖: %s", gotHost)
	}
	if gotRange != "" {
		t.Fatalf("自定义头不该带 Range: %s", gotRange)
	}
}
