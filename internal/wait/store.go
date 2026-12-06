package wait

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// MemStore 是内存存储，供测试与演示使用；进程重启即丢失，生产应用 FileStore。
type MemStore struct {
	mu   sync.Mutex
	data map[string]Record
}

// NewMemStore 建内存存储。
func NewMemStore() *MemStore {
	return &MemStore{data: map[string]Record{}}
}

// Put 写入或覆盖一条等待标记。
func (s *MemStore) Put(r Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[key(r.TaskID, r.Step)] = r
	return nil
}

// All 返回全部等待标记，按 TaskID、Step 排序。
func (s *MemStore) All() ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Record, 0, len(s.data))
	for _, r := range s.data {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TaskID != out[j].TaskID {
			return out[i].TaskID < out[j].TaskID
		}
		return out[i].Step < out[j].Step
	})
	return out, nil
}

// FileStore 把等待标记写成 JSON 文件，Put 成功返回时已落盘。
type FileStore struct {
	mu   sync.Mutex
	path string
}

// NewFileStore 建文件存储。
func NewFileStore(path string) *FileStore { return &FileStore{path: path} }

// Put 原子地写入一条等待标记：同 key 覆盖，新 key 追加。
func (s *FileStore) Put(r Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	recs, err := s.load()
	if err != nil {
		return err
	}
	replaced := false
	for i := range recs {
		if key(recs[i].TaskID, recs[i].Step) == key(r.TaskID, r.Step) {
			recs[i] = r
			replaced = true
			break
		}
	}
	if !replaced {
		recs = append(recs, r)
	}

	b, err := json.MarshalIndent(recs, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".wait-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, s.path)
}

// All 读取全部等待标记。
func (s *FileStore) All() ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

func (s *FileStore) load() ([]Record, error) {
	b, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(b) == 0 {
		return nil, nil
	}
	var recs []Record
	if err := json.Unmarshal(b, &recs); err != nil {
		return nil, err
	}
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].TaskID != recs[j].TaskID {
			return recs[i].TaskID < recs[j].TaskID
		}
		return recs[i].Step < recs[j].Step
	})
	return recs, nil
}
