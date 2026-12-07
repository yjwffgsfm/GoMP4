package main

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type fileInfo struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
	Part  bool   `json:"part"`
}

func (a *app) handleFiles(w http.ResponseWriter, r *http.Request) {
	dir, err := a.downloadDir("")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	files := []fileInfo{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, fileInfo{
			Name:  e.Name(),
			Size:  info.Size(),
			MTime: info.ModTime().Unix(),
			Part:  strings.HasSuffix(e.Name(), ".part"),
		})
	}
	sort.SliceStable(files, func(i, j int) bool { return files[i].MTime > files[j].MTime })
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "files": files, "dir": a.dlDir})
}

func (a *app) handleDeleteFile(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		writeErr(w, http.StatusBadRequest, errString("缺少 name 参数"))
		return
	}
	dir, err := a.downloadDir("")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	target := filepath.Join(dir, filepath.Base(name))
	absDir, _ := filepath.Abs(dir)
	absTarget, _ := filepath.Abs(target)
	if !strings.HasPrefix(absTarget, absDir+string(os.PathSeparator)) {
		writeErr(w, http.StatusBadRequest, errString("路径不合法"))
		return
	}
	if err := os.Remove(absTarget); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *app) handleGetFile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		writeErr(w, http.StatusBadRequest, errString("缺少文件名"))
		return
	}
	dir, err := a.downloadDir("")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	clean := filepath.Base(name)
	full := filepath.Join(dir, clean)
	f, err := os.Open(full)
	if err != nil {
		writeErr(w, http.StatusNotFound, errString("文件不存在"))
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !fi.Mode().IsRegular() {
		writeErr(w, http.StatusNotFound, errString("文件不存在"))
		return
	}
	w.Header().Set("Content-Disposition", contentDisposition(clean))
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, clean, fi.ModTime(), f)
}

func contentDisposition(name string) string {
	ascii := make([]rune, 0, len(name))
	for _, r := range name {
		if r < 128 && r != '"' && r != '\\' {
			ascii = append(ascii, r)
		} else {
			ascii = append(ascii, '_')
		}
	}
	return `attachment; filename="` + string(ascii) + `"; filename*=UTF-8''` + urlEncode(name)
}

func urlEncode(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteString("%")
			b.WriteString(strings.ToUpper(hex2(c)))
		}
	}
	return b.String()
}

func hex2(b byte) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[b>>4], digits[b&0x0f]})
}

type errString string

func (e errString) Error() string { return string(e) }
