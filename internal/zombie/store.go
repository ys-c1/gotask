package zombie

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// Store 是队列任务记录的持久化抽象。生产用 FileStore（重启可回查），
// 测试/仿真可用 MemStore。
type Store interface {
	// Upsert 插入或更新一条任务记录并持久化。
	Upsert(t *Task) error
	// Get 返回任务副本；不存在时 ok=false。
	Get(id string) (Task, bool)
	// List 返回全部任务副本，按 ID 排序保证扫描与输出确定。
	List() []Task
}

// MemStore 是内存实现，仅用于单元测试与不落盘的演示。
type MemStore struct {
	mu    sync.Mutex
	tasks map[string]*Task
}

// NewMemStore 建内存存储。
func NewMemStore() *MemStore {
	return &MemStore{tasks: map[string]*Task{}}
}

// Upsert 实现 Store。
func (m *MemStore) Upsert(t *Task) error {
	if t == nil || t.ID == "" {
		return ErrTaskNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *t
	m.tasks[t.ID] = &cp
	return nil
}

// Get 实现 Store。
func (m *MemStore) Get(id string) (Task, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return Task{}, false
	}
	return *t, true
}

// List 实现 Store。
func (m *MemStore) List() []Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// fileData 是 tasks.json 的落盘结构。
type fileData struct {
	Version int     `json:"version"`
	Tasks   []*Task `json:"tasks"`
}

// FileStore 把全部队列任务原子落盘到 <dir>/tasks.json。
// 每次 Upsert 都全量原子替换（临时文件 + rename + fsync），
// 调度器重启后 NewFileStore 即加载，LastProgressAt 等信号随之恢复。
type FileStore struct {
	path  string
	mu    sync.Mutex
	tasks map[string]*Task
}

// NewFileStore 打开（必要时创建）目录并加载 tasks.json。
func NewFileStore(dir string) (*FileStore, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	fs := &FileStore{
		path:  filepath.Join(dir, "tasks.json"),
		tasks: map[string]*Task{},
	}
	if err := fs.load(); err != nil {
		return nil, err
	}
	return fs, nil
}

// Path 返回落盘文件路径。
func (f *FileStore) Path() string { return f.path }

func (f *FileStore) load() error {
	raw, err := os.ReadFile(f.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var data fileData
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}
	for _, t := range data.Tasks {
		if t != nil && t.ID != "" {
			cp := *t
			f.tasks[t.ID] = &cp
		}
	}
	return nil
}

// persist 在持锁状态下原子写盘。
func (f *FileStore) persistLocked() error {
	data := fileData{Version: 1, Tasks: make([]*Task, 0, len(f.tasks))}
	ids := make([]string, 0, len(f.tasks))
	for id := range f.tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		cp := *f.tasks[id]
		data.Tasks = append(data.Tasks, &cp)
	}
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	// fsync 后再 rename，保证崩溃/重启后记录可读且不丢最近一次进度时间。
	if fh, err := os.Open(tmp); err == nil {
		_ = fh.Sync()
		_ = fh.Close()
	}
	return os.Rename(tmp, f.path)
}

// Upsert 实现 Store。
func (f *FileStore) Upsert(t *Task) error {
	if t == nil || t.ID == "" {
		return ErrTaskNotFound
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *t
	f.tasks[t.ID] = &cp
	return f.persistLocked()
}

// Get 实现 Store。
func (f *FileStore) Get(id string) (Task, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok {
		return Task{}, false
	}
	return *t, true
}

// List 实现 Store。
func (f *FileStore) List() []Task {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Task, 0, len(f.tasks))
	for _, t := range f.tasks {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
