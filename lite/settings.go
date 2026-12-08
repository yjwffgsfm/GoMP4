package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

// Settings 是落在 ./config/settings.json 的可调项。
type Settings struct {
	Concurrency    int    `json:"concurrency"`
	UserAgent      string `json:"userAgent"`
	AutoRemux      bool   `json:"autoRemux"`
	SaveSubdir     string `json:"saveSubdir"`
	DefaultCookie  string `json:"defaultCookie"`
	DeleteSegments bool   `json:"deleteSegments"`
	// HeaderRules 记住「哪个域名用过哪些自定义请求头」，下次自动套用。
	HeaderRules map[string]string `json:"headerRules,omitempty"`
}

// settingsStore 用「不可变快照 + 原子换指针」的方式提供读取：
// Get 不再克隆 map，热路径上没有锁也没有分配。快照发出后视作只读，
// 写入一律走 Set / RememberHeaders（整份替换）。
type settingsStore struct {
	path      string
	defaultUA string
	writeMu   sync.Mutex
	snap      atomic.Pointer[Settings]
}

func newSettingsStore(path string, defaultConcurrency int, envUA string) *settingsStore {
	st := &settingsStore{path: path, defaultUA: envUA}
	if st.defaultUA == "" {
		st.defaultUA = defaultUA
	}
	s := Settings{
		Concurrency:    defaultConcurrency,
		AutoRemux:      true,
		DeleteSegments: true,
		HeaderRules:    map[string]string{},
	}
	if s.Concurrency < 1 {
		s.Concurrency = 8
	}
	if data, err := os.ReadFile(path); err == nil {
		var loaded Settings
		if json.Unmarshal(data, &loaded) == nil {
			// 老配置没有 deleteSegments 字段时，按「删除分片」处理
			var raw map[string]json.RawMessage
			if json.Unmarshal(data, &raw) == nil {
				if _, ok := raw["deleteSegments"]; !ok {
					loaded.DeleteSegments = true
				}
			}
			s = loaded
		}
	}
	if s.HeaderRules == nil {
		s.HeaderRules = map[string]string{}
	}
	normalizeSettings(&s)
	st.snap.Store(&s)
	return st
}

func normalizeSettings(s *Settings) {
	if s.Concurrency < 1 {
		s.Concurrency = 1
	}
	if s.Concurrency > 32 {
		s.Concurrency = 32
	}
	s.SaveSubdir = strings.Trim(s.SaveSubdir, "/")
	s.SaveSubdir = strings.ReplaceAll(s.SaveSubdir, "..", "")
	if s.HeaderRules == nil {
		s.HeaderRules = map[string]string{}
	}
}

func cloneRules(in map[string]string) map[string]string {
	out := make(map[string]string, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

// Get 返回当前快照。调用方只读；要改请走 Set。
func (st *settingsStore) Get() Settings {
	return *st.snap.Load()
}

// Agent 返回实际使用的 UA（留空则用内置 Chrome UA）。
func (st *settingsStore) Agent() string {
	if s := st.snap.Load(); s.UserAgent != "" {
		return s.UserAgent
	}
	return st.defaultUA
}

// HeaderRule 取某个域名记下的自定义请求头。
func (st *settingsStore) HeaderRule(host string) string {
	return st.snap.Load().HeaderRules[normalizeHost(host)]
}

// RememberHeaders 记住某个域名用过的自定义请求头（空值表示清除）。
func (st *settingsStore) RememberHeaders(host, raw string) {
	key := normalizeHost(host)
	if key == "" {
		return
	}
	st.writeMu.Lock()
	defer st.writeMu.Unlock()
	cur := *st.snap.Load()
	cur.HeaderRules = cloneRules(cur.HeaderRules)
	if strings.TrimSpace(raw) == "" {
		delete(cur.HeaderRules, key)
	} else {
		cur.HeaderRules[key] = strings.TrimSpace(raw)
	}
	st.storeLocked(cur)
}

func (st *settingsStore) Set(ns Settings) error {
	st.writeMu.Lock()
	defer st.writeMu.Unlock()
	ns.HeaderRules = cloneRules(ns.HeaderRules)
	return st.storeLocked(ns)
}

func (st *settingsStore) storeLocked(ns Settings) error {
	normalizeSettings(&ns)
	st.snap.Store(&ns)
	data, err := json.MarshalIndent(ns, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(st.path), 0o755); err != nil {
		return err
	}
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, st.path)
}
