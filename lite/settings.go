package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

type settingsStore struct {
	mu        sync.RWMutex
	writeMu   sync.Mutex
	path      string
	s         Settings
	defaultUA string
}

func newSettingsStore(path string, defaultConcurrency int, envUA string) *settingsStore {
	st := &settingsStore{path: path, defaultUA: envUA}
	if st.defaultUA == "" {
		st.defaultUA = defaultUA
	}
	st.s = Settings{
		Concurrency:    defaultConcurrency,
		UserAgent:      "",
		AutoRemux:      true,
		DeleteSegments: true,
		HeaderRules:    map[string]string{},
	}
	if st.s.Concurrency < 1 {
		st.s.Concurrency = 8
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
			st.s = loaded
		}
	}
	if st.s.HeaderRules == nil {
		st.s.HeaderRules = map[string]string{}
	}
	st.normalize()
	return st
}

func (st *settingsStore) normalize() {
	if st.s.Concurrency < 1 {
		st.s.Concurrency = 1
	}
	if st.s.Concurrency > 32 {
		st.s.Concurrency = 32
	}
	st.s.SaveSubdir = strings.Trim(st.s.SaveSubdir, "/")
	st.s.SaveSubdir = strings.ReplaceAll(st.s.SaveSubdir, "..", "")
	if st.s.HeaderRules == nil {
		st.s.HeaderRules = map[string]string{}
	}
}

func (st *settingsStore) Get() Settings {
	st.mu.RLock()
	defer st.mu.RUnlock()
	cp := st.s
	cp.HeaderRules = map[string]string{}
	for k, v := range st.s.HeaderRules {
		cp.HeaderRules[k] = v
	}
	return cp
}

// Agent 返回实际使用的 UA（留空则用内置 Chrome UA）。
func (st *settingsStore) Agent() string {
	st.mu.RLock()
	defer st.mu.RUnlock()
	if st.s.UserAgent != "" {
		return st.s.UserAgent
	}
	return st.defaultUA
}

// HeaderRule 取某个域名记下的自定义请求头。
func (st *settingsStore) HeaderRule(host string) string {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.s.HeaderRules[normalizeHost(host)]
}

// RememberHeaders 记住某个域名用过的自定义请求头（空值表示清除）。
func (st *settingsStore) RememberHeaders(host, raw string) {
	key := normalizeHost(host)
	if key == "" {
		return
	}
	st.mu.Lock()
	if strings.TrimSpace(raw) == "" {
		delete(st.s.HeaderRules, key)
	} else {
		st.s.HeaderRules[key] = strings.TrimSpace(raw)
	}
	cur := st.s
	st.mu.Unlock()
	st.write(cur)
}

func (st *settingsStore) Set(ns Settings) error {
	st.mu.Lock()
	st.s = ns
	st.normalize()
	cur := st.s
	st.mu.Unlock()
	return st.write(cur)
}

func (st *settingsStore) write(cur Settings) error {
	st.writeMu.Lock()
	defer st.writeMu.Unlock()
	data, err := json.MarshalIndent(cur, "", "  ")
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
