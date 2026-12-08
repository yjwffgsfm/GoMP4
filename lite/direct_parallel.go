package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// 多连接直链：把文件切成 8MiB 块并行拉。对高 RTT 链路（机房到 CDN）通常能到 3–6 倍，
// 每块独立落盘并按已有大小续传，暂停/继续语义与单流一致。
const directChunkSize = 8 << 20

// minParallelSize 太小的文件并行反而慢，直接走单流。
const minParallelSize = directChunkSize

var copyPool = sync.Pool{New: func() any { b := make([]byte, 512<<10); return &b }}

// copyBuffered 用池化大缓冲拷贝，避免每次 io.Copy 都分配 32KB。
func copyBuffered(dst io.Writer, src io.Reader) (int64, error) {
	bp := copyPool.Get().(*[]byte)
	n, err := io.CopyBuffer(dst, src, *bp)
	copyPool.Put(bp)
	return n, err
}

func withRange(o reqOpts, start, end int64) reqOpts {
	o.Range = fmt.Sprintf("bytes=%d-%d", start, end)
	return o
}

func totalFromContentRange(cr string) int64 {
	idx := strings.LastIndexByte(cr, '/')
	if idx < 0 {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(cr[idx+1:]), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func chunkPath(dir string, i int) string {
	return filepath.Join(dir, fmt.Sprintf("%06d.part", i))
}

// directParallel 尝试多连接下载。handled=false 表示这台服务器不适合并行，
// 交给原来的单流实现（保留 .part 续传）。
func (a *app) directParallel(ctx context.Context, t *Task, req downloadReq, opts reqOpts, name, dir, part string) (bool, error) {
	conns := a.directConns
	if conns < 2 {
		return false, nil
	}
	resp, err := a.fetcher.stream(ctx, req.URL, withRange(opts.child(), 0, 0))
	if err != nil {
		return false, nil
	}
	total := int64(0)
	if resp.StatusCode == 206 {
		total = totalFromContentRange(resp.Header.Get("Content-Range"))
	}
	_ = resp.Body.Close()
	if total < minParallelSize {
		return false, nil
	}

	chunkCount := int((total + directChunkSize - 1) / directChunkSize)
	tmpDir := filepath.Join(a.dataDir, "tmp", "direct-"+t.ID)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return false, nil
	}

	sizes := make([]int64, chunkCount)
	var existing int64
	for i := 0; i < chunkCount; i++ {
		if fi, err := os.Stat(chunkPath(tmpDir, i)); err == nil && fi.Size() > 0 {
			sizes[i] = fi.Size()
			existing += fi.Size()
		}
	}
	t.setTotal(total)
	t.mu.Lock()
	t.Done = existing
	t.mu.Unlock()

	sem := make(chan struct{}, conns)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	var rangeBroken bool

	setErr := func(err error) {
		mu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		mu.Unlock()
	}

	for i := 0; i < chunkCount; i++ {
		off := int64(i) * directChunkSize
		limit := int64(directChunkSize)
		if off+limit > total {
			limit = total - off
		}
		if sizes[i] >= limit {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, off, limit int64) {
			defer wg.Done()
			defer func() { <-sem }()
			have := sizes[i]
			start := off + have
			end := off + limit - 1
			resp, err := a.fetcher.stream(ctx, req.URL, withRange(opts.child(), start, end))
			if err != nil {
				setErr(fmt.Errorf("第 %d 块：%v", i, err))
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != 206 {
				mu.Lock()
				rangeBroken = true
				if firstErr == nil {
					firstErr = fmt.Errorf("服务器不接受分段请求（HTTP %d）", resp.StatusCode)
				}
				mu.Unlock()
				return
			}
			f, err := os.OpenFile(chunkPath(tmpDir, i), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
			if err != nil {
				setErr(err)
				return
			}
			n, copyErr := copyBuffered(&taskWriter{t: t, w: f}, resp.Body)
			closeErr := f.Close()
			if copyErr != nil {
				setErr(fmt.Errorf("第 %d 块写入：%v", i, copyErr))
				return
			}
			if closeErr != nil {
				setErr(closeErr)
				return
			}
			if have+n != limit {
				setErr(fmt.Errorf("第 %d 块长度不符：要 %d 字节，收到 %d", i, limit, have+n))
			}
		}(i, off, limit)
	}
	wg.Wait()

	if rangeBroken {
		// 服务器中途不认分段：清干净后回退单流，别把进度算重。
		_ = os.RemoveAll(tmpDir)
		t.mu.Lock()
		t.Done = 0
		t.mu.Unlock()
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return true, err
	}
	if firstErr != nil {
		return true, firstErr
	}

	// 拼成 .part：预分配总长，再逐块写入。
	out, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return true, fmt.Errorf("无法写入 %s：%v", part, err)
	}
	if err := out.Truncate(total); err != nil {
		_ = out.Close()
		return true, err
	}
	written := int64(0)
	for i := 0; i < chunkCount; i++ {
		src, err := os.Open(chunkPath(tmpDir, i))
		if err != nil {
			_ = out.Close()
			return true, err
		}
		n, err := io.Copy(out, src)
		_ = src.Close()
		if err != nil {
			_ = out.Close()
			return true, err
		}
		written += n
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return true, err
	}
	if err := out.Close(); err != nil {
		return true, err
	}
	if written != total {
		return true, fmt.Errorf("拼接后长度不符：要 %d 字节，实际 %d", total, written)
	}

	final := filepath.Join(dir, a.uniqueName(dir, name))
	if err := os.Rename(part, final); err != nil {
		return true, err
	}
	_ = os.RemoveAll(tmpDir)
	t.setPath(final)
	t.setTotal(total)
	t.mu.Lock()
	t.Done = total
	t.mu.Unlock()
	return true, nil
}
