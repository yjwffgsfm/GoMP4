//go:build !windows

package main

import "syscall"

// diskFree 返回目录所在文件系统可用字节数。
func diskFree(dir string) int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize)
}
