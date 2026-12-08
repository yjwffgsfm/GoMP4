package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSettingsSnapshotIsolation(t *testing.T) {
	st := newSettingsStore(filepath.Join(t.TempDir(), "settings.json"), 8, "")
	st.RememberHeaders("Example.COM", "Referer: https://a/")

	before := st.Get()
	if rule := st.HeaderRule("example.com"); rule != "Referer: https://a/" {
		t.Fatalf("规则=%q", rule)
	}

	if err := st.Set(Settings{Concurrency: 99, AutoRemux: false, DeleteSegments: false, HeaderRules: before.HeaderRules}); err != nil {
		t.Fatal(err)
	}
	if c := st.Get().Concurrency; c != 32 {
		t.Fatalf("并发应被夹到 32，得到 %d", c)
	}
	if st.Get().AutoRemux {
		t.Fatal("Set 后 AutoRemux 应为 false")
	}
	// 旧快照不应被新写入改写
	if before.Concurrency != 8 {
		t.Fatalf("旧快照被改了: %d", before.Concurrency)
	}
	if rule := st.HeaderRule("example.com"); rule != "Referer: https://a/" {
		t.Fatalf("规则应保留: %q", rule)
	}
}

func TestSettingsPersistAndReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	st := newSettingsStore(path, 4, "")
	st.RememberHeaders("a.example", "X-Token: 1")
	if err := st.Set(Settings{Concurrency: 6, AutoRemux: true, DeleteSegments: false, HeaderRules: map[string]string{"a.example": "X-Token: 1"}}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("落盘 JSON 坏了: %v", err)
	}
	if _, ok := raw["deleteSegments"]; !ok {
		t.Fatal("deleteSegments 应显式落盘")
	}

	again := newSettingsStore(path, 8, "")
	if c := again.Get().Concurrency; c != 6 {
		t.Fatalf("重载后并发=%d", c)
	}
	if rule := again.HeaderRule("a.example"); rule != "X-Token: 1" {
		t.Fatalf("重载后规则=%q", rule)
	}
}

func TestSettingsLegacyDeleteSegmentsDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{"concurrency":4,"autoRemux":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	st := newSettingsStore(path, 8, "")
	if !st.Get().DeleteSegments {
		t.Fatal("老配置缺 deleteSegments 时应默认删除分片")
	}
}

func TestTaskManagerStateMachine(t *testing.T) {
	a := newTestApp(t)
	m := a.tasks

	paused := newTask("t2", "https://x/a.mp4", "file")
	paused.State = statePaused
	paused.CreatedAt = 200
	m.add(paused)

	got, err := m.begin("t2")
	if err != nil {
		t.Fatalf("暂停的任务应可继续: %v", err)
	}
	if got.snapshot().State != stateQueued {
		t.Fatalf("begin 后状态=%s", got.snapshot().State)
	}

	running := newTask("t3", "https://x/b.mp4", "file")
	running.State = stateRunning
	running.CreatedAt = 300
	m.add(running)
	if _, err := m.begin("t3"); err == nil {
		t.Fatal("运行中的任务不该能重复开始")
	}
	if _, err := m.begin("nope"); err == nil {
		t.Fatal("不存在的任务应报错")
	}

	old := newTask("t1", "https://x/c.mp4", "file")
	old.CreatedAt = 100
	m.add(old)
	list := m.list()
	if len(list) != 3 || list[0].ID != "t3" || list[2].ID != "t1" {
		t.Fatalf("列表顺序不对: %+v", list)
	}
	if !m.remove("t1") {
		t.Fatal("删除应成功")
	}
	if m.remove("t1") {
		t.Fatal("重复删除应返回 false")
	}
}

func TestTaskManagerPersistsBurstAdds(t *testing.T) {
	a := newTestApp(t)
	m := a.tasks
	const n = 40
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			m.add(newTask(fmt.Sprintf("burst%02d", i), "https://x/a.mp4", "file"))
		}(i)
	}
	wg.Wait()

	deadline := time.Now().Add(3 * time.Second)
	var saved []Task
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(m.savePath)
		if err == nil && json.Unmarshal(data, &saved) == nil && len(saved) >= n {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(saved) < n {
		t.Fatalf("并发新增后只落盘 %d/%d 条", len(saved), n)
	}
}

func TestTaskManagerLoadMarksInterrupted(t *testing.T) {
	a := newTestApp(t)
	path := filepath.Join(a.dataDir, "tasks.json")
	blob := `[{"id":"x1","url":"https://a","kind":"file","state":"running"},{"id":"x2","url":"https://b","kind":"hls","state":"queued"},{"id":"x3","url":"https://c","kind":"file","state":"done"}]`
	if err := os.WriteFile(path, []byte(blob), 0o644); err != nil {
		t.Fatal(err)
	}
	m := newTaskManager(a)
	for _, id := range []string{"x1", "x2"} {
		task, ok := m.byID[id]
		if !ok {
			t.Fatalf("任务 %s 没恢复", id)
		}
		if task.State != stateInterrupted {
			t.Fatalf("任务 %s 状态=%s", id, task.State)
		}
	}
	if m.byID["x3"].State != stateDone {
		t.Fatal("已完成任务不该被改写")
	}
}

func TestTaskPauseSemantics(t *testing.T) {
	a := newTestApp(t)
	tsk := newTask("p1", "https://x/a.mp4", "file")
	tsk.State = stateRunning
	a.tasks.add(tsk)

	done := make(chan struct{})
	a.tasks.run(tsk, func(ctx context.Context) error {
		<-ctx.Done()
		close(done)
		return ctx.Err()
	})

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		tsk.mu.Lock()
		ready := tsk.cancel != nil
		tsk.mu.Unlock()
		if ready {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !a.tasks.pause("p1") {
		t.Fatal("运行中的任务应能暂停")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("暂停后没有退出")
	}
	for time.Now().Before(deadline) {
		if tsk.snapshot().State == statePaused {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("暂停后状态=%s", tsk.snapshot().State)
}
