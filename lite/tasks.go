package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const (
	stateQueued      = "queued"
	stateRunning     = "running"
	stateDone        = "done"
	stateFailed      = "failed"
	stateCanceled    = "canceled"
	statePaused      = "paused"
	stateInterrupted = "interrupted"
)

type Task struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	URL        string `json:"url"`
	Kind       string `json:"kind"`
	Variant    string `json:"variant"`
	Referer    string `json:"referer"`
	HeadersRaw string `json:"headers"`
	Proxy      string `json:"proxy"`
	Subdir     string `json:"subdir"`
	Format     string `json:"format"`
	AudioURL   string `json:"audioUrl"`
	State      string `json:"state"`
	Done       int64  `json:"done"`
	Total      int64  `json:"total"`
	SegDone    int    `json:"segDone"`
	SegTotal   int    `json:"segTotal"`
	Speed      int64  `json:"speed"`
	Err        string `json:"err"`
	Path       string `json:"path"`
	Note       string `json:"note"`
	CreatedAt  int64  `json:"createdAt"`
	FinishedAt int64  `json:"finishedAt"`

	mu        sync.Mutex
	pause     bool
	cancel    context.CancelFunc
	lastBytes int64
	lastTick  time.Time
}

func newTask(id, rawURL, kind string) *Task {
	return &Task{ID: id, URL: rawURL, Kind: kind, State: stateQueued, CreatedAt: time.Now().Unix()}
}

func (t *Task) setState(s string) {
	t.mu.Lock()
	t.State = s
	if s != stateRunning && s != stateQueued {
		t.FinishedAt = time.Now().Unix()
	}
	t.mu.Unlock()
}

func (t *Task) fail(err error) {
	if err == nil {
		return
	}
	t.mu.Lock()
	t.Err = err.Error()
	t.mu.Unlock()
	t.setState(stateFailed)
}

// markPaused/takePaused 区分「暂停」和「取消」：两者都是取消运行中的请求，
// 区别只在收尾时把任务标成 paused 还是 canceled。
func (t *Task) markPaused() {
	t.mu.Lock()
	t.pause = true
	t.mu.Unlock()
}

func (t *Task) takePaused() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.pause
	t.pause = false
	return p
}

func (t *Task) addBytes(n int64) {
	if n <= 0 {
		return
	}
	t.mu.Lock()
	t.Done += n
	now := time.Now()
	if t.lastTick.IsZero() {
		t.lastTick = now
		t.lastBytes = t.Done
	} else if d := now.Sub(t.lastTick); d >= 400*time.Millisecond {
		t.Speed = int64(float64(t.Done-t.lastBytes) / d.Seconds())
		t.lastBytes = t.Done
		t.lastTick = now
	}
	t.mu.Unlock()
}

func (t *Task) setSegDone(n int) {
	t.mu.Lock()
	t.SegDone = n
	t.mu.Unlock()
}

func (t *Task) addSeg() {
	t.mu.Lock()
	t.SegDone++
	t.mu.Unlock()
}

func (t *Task) setTotal(n int64) {
	t.mu.Lock()
	t.Total = n
	t.mu.Unlock()
}

func (t *Task) setName(name string) {
	t.mu.Lock()
	t.Name = name
	t.mu.Unlock()
}

func (t *Task) setPath(p string) {
	t.mu.Lock()
	t.Path = p
	t.mu.Unlock()
}

func (t *Task) setSegTotal(n int) {
	t.mu.Lock()
	t.SegTotal = n
	t.mu.Unlock()
}

func (t *Task) snapshot() Task {
	t.mu.Lock()
	defer t.mu.Unlock()
	return Task{
		ID: t.ID, Name: t.Name, URL: t.URL, Kind: t.Kind, State: t.State,
		Variant: t.Variant, Referer: t.Referer,
		HeadersRaw: t.HeadersRaw, Proxy: t.Proxy, Subdir: t.Subdir, Format: t.Format, AudioURL: t.AudioURL,
		Done: t.Done, Total: t.Total, SegDone: t.SegDone, SegTotal: t.SegTotal,
		Speed: t.Speed, Err: t.Err, Path: t.Path, Note: t.Note,
		CreatedAt: t.CreatedAt, FinishedAt: t.FinishedAt,
	}
}

type taskManager struct {
	app      *app
	mu       sync.Mutex
	byID     map[string]*Task
	order    []string
	savePath string
	seq      int
	saving   bool
}

func newTaskManager(a *app) *taskManager {
	m := &taskManager{
		app:      a,
		byID:     map[string]*Task{},
		savePath: filepath.Join(a.dataDir, "tasks.json"),
	}
	m.load()
	return m
}

func (m *taskManager) load() {
	data, err := os.ReadFile(m.savePath)
	if err != nil {
		return
	}
	var list []Task
	if err := json.Unmarshal(data, &list); err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range list {
		// 直接取切片元素的指针：Task 内含 sync.Mutex，不能按值复制
		t := &list[i]
		if t.State == stateRunning || t.State == stateQueued {
			t.State = stateInterrupted
			t.Note = "服务重启，任务中断"
		}
		m.byID[t.ID] = t
		m.order = append(m.order, t.ID)
	}
	if len(m.order) > 200 {
		m.order = m.order[len(m.order)-200:]
	}
}

func (m *taskManager) save() {
	m.mu.Lock()
	if m.saving {
		m.mu.Unlock()
		return
	}
	m.saving = true
	list := make([]Task, 0, len(m.order))
	for _, id := range m.order {
		if t, ok := m.byID[id]; ok {
			list = append(list, t.snapshot())
		}
	}
	path := m.savePath
	m.mu.Unlock()

	data, err := json.MarshalIndent(list, "", "  ")
	if err == nil {
		tmp := path + ".tmp"
		if os.WriteFile(tmp, data, 0o644) == nil {
			_ = os.Rename(tmp, path)
		}
	}
	m.mu.Lock()
	m.saving = false
	m.mu.Unlock()
}

func (m *taskManager) newID() string {
	m.mu.Lock()
	m.seq++
	seq := m.seq
	m.mu.Unlock()
	return fmt.Sprintf("%x%02d", time.Now().Unix(), seq%100)
}

func (m *taskManager) add(t *Task) {
	m.mu.Lock()
	m.byID[t.ID] = t
	m.order = append(m.order, t.ID)
	if len(m.order) > 200 {
		drop := m.order[0]
		m.order = m.order[1:]
		delete(m.byID, drop)
	}
	m.mu.Unlock()
	m.save()
}

func (m *taskManager) list() []Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Task, 0, len(m.order))
	for _, id := range m.order {
		if t, ok := m.byID[id]; ok {
			out = append(out, t.snapshot())
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

func (m *taskManager) cancel(id string) bool {
	m.mu.Lock()
	t, ok := m.byID[id]
	m.mu.Unlock()
	if !ok {
		return false
	}
	t.mu.Lock()
	cancel := t.cancel
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return true
}

// pause 停止运行但保留状态为「已暂停」，分片留在临时目录，点继续可以接着下。
func (m *taskManager) pause(id string) bool {
	m.mu.Lock()
	t, ok := m.byID[id]
	m.mu.Unlock()
	if !ok {
		return false
	}
	t.mu.Lock()
	cancel := t.cancel
	t.mu.Unlock()
	if cancel == nil {
		return false
	}
	t.markPaused()
	cancel()
	return true
}

func (m *taskManager) remove(id string) bool {
	m.mu.Lock()
	if t, ok := m.byID[id]; ok {
		t.mu.Lock()
		cancel := t.cancel
		t.mu.Unlock()
		if cancel != nil {
			cancel() // 还在跑就先停掉，再删记录
		}
	}
	_, ok := m.byID[id]
	if ok {
		delete(m.byID, id)
		for i, v := range m.order {
			if v == id {
				m.order = append(m.order[:i], m.order[i+1:]...)
				break
			}
		}
	}
	m.mu.Unlock()
	if ok {
		m.save()
	}
	return ok
}

func (m *taskManager) removeFinished() {
	m.mu.Lock()
	keep := make([]string, 0, len(m.order))
	for _, id := range m.order {
		t, ok := m.byID[id]
		if !ok {
			continue
		}
		st := t.snapshot().State
		if st == stateDone || st == stateFailed || st == stateCanceled || st == stateInterrupted {
			delete(m.byID, id)
			continue
		}
		keep = append(keep, id)
	}
	m.order = keep
	m.mu.Unlock()
	m.save()
}

// run 把任务丢到后台跑，统一处理取消/失败/完成。
func (m *taskManager) run(t *Task, fn func(ctx context.Context) error) {
	ctx, cancel := context.WithCancel(context.Background())
	t.mu.Lock()
	t.cancel = cancel
	t.State = stateRunning
	t.mu.Unlock()
	m.save()

	go func() {
		defer cancel()
		err := fn(ctx)
		t.mu.Lock()
		t.cancel = nil
		t.mu.Unlock()
		if err == nil {
			if snap := t.snapshot(); snap.Path != "" {
				go m.app.thumbForTask(t.ID, snap.Path)
			}
		}
		switch {
		case t.takePaused():
			t.setState(statePaused)
		case ctx.Err() == context.Canceled:
			t.setState(stateCanceled)
		case err != nil:
			t.fail(err)
		default:
			t.setState(stateDone)
		}
		m.save()
	}()
}
