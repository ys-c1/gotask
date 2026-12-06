package audit

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// Sink 是审计记录的落盘目标。实现必须是并发安全的。
type Sink interface {
	Append(rec *Record) error
}

// MemorySink 是内存审计槽，用于测试与并排核对。
type MemorySink struct {
	mu      sync.Mutex
	records []*Record
}

// NewMemorySink 建内存槽。
func NewMemorySink() *MemorySink { return &MemorySink{} }

// Append 复制一份记录后保存，避免调用方后续修改影响槽内数据。
func (m *MemorySink) Append(rec *Record) error {
	cp := *rec
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records = append(m.records, &cp)
	return nil
}

// All 返回全部记录的副本（按写入顺序）。
func (m *MemorySink) All() []*Record {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Record, len(m.records))
	for i, r := range m.records {
		cp := *r
		out[i] = &cp
	}
	return out
}

// CountPhase 统计指定阶段的记录数。
func (m *MemorySink) CountPhase(phase Phase) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, r := range m.records {
		if r.Phase == phase {
			n++
		}
	}
	return n
}

// FileSink 是 append-only 的 JSONL 审计文件：每行一条 Record。
type FileSink struct {
	mu    sync.Mutex
	path  string
	f     *os.File
	fsync bool
}

// NewFileSink 以追加模式打开（必要时创建）审计文件。
func NewFileSink(path string) (*FileSink, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("打开主审计文件 %s: %w", path, err)
	}
	return &FileSink{path: path, f: f}, nil
}

// Path 返回审计文件路径。
func (s *FileSink) Path() string { return s.path }

// EnableFsync 让每次写入后 fsync（更强持久化，吞吐更低）。
func (s *FileSink) EnableFsync() *FileSink {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fsync = true
	return s
}

// Append 写一行 JSON。
func (s *FileSink) Append(rec *Record) error {
	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("序列化审计记录: %w", err)
	}
	line = append(line, '\n')
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.f.Write(line); err != nil {
		return fmt.Errorf("写主审计文件 %s: %w", s.path, err)
	}
	if s.fsync {
		if err := s.f.Sync(); err != nil {
			return fmt.Errorf("fsync 审计文件 %s: %w", s.path, err)
		}
	}
	return nil
}

// Close 关闭文件。
func (s *FileSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.f.Close()
}

// TempSpool 是 P-1 的降级审计槽：主审计槽写不进时，把记录追加到
// 临时目录下的 JSONL 临时文件（gotask-audit-*.jsonl）。
// 进程内复用同一个临时文件，路径通过 Path 暴露给 Record.FallbackPath。
type TempSpool struct {
	dir  string
	mu   sync.Mutex
	f    *os.File
	path string
}

// NewTempSpool 在 dir 下创建一个降级临时文件；dir 为空时用 os.TempDir()。
func NewTempSpool(dir string) (*TempSpool, error) {
	if dir == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("创建降级临时目录 %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, "gotask-audit-*.jsonl")
	if err != nil {
		return nil, fmt.Errorf("创建审计降级临时文件: %w", err)
	}
	return &TempSpool{dir: dir, f: f, path: f.Name()}, nil
}

// Dir 返回降级目录。
func (s *TempSpool) Dir() string { return s.dir }

// Path 返回当前临时文件路径。
func (s *TempSpool) Path() string { return s.path }

// Append 向临时文件追加一行 JSON。
func (s *TempSpool) Append(rec *Record) error {
	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("序列化降级审计记录: %w", err)
	}
	line = append(line, '\n')
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.f.Write(line); err != nil {
		return fmt.Errorf("写降级临时文件 %s: %w", s.path, err)
	}
	if err := s.f.Sync(); err != nil {
		return fmt.Errorf("fsync 降级临时文件 %s: %w", s.path, err)
	}
	return nil
}

// Close 关闭临时文件。
func (s *TempSpool) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.f.Close()
}

// spoolPattern 是降级临时文件的匹配模式。
const spoolPattern = "gotask-audit-*.jsonl"

// DrainSpool 把 dir 下所有降级临时文件中的审计记录回灌到 dst，
// 每条成功写入后删除对应临时文件。返回回灌条数。
// 主审计槽恢复后由运维/启动任务调用，完成降级闭环。
func DrainSpool(dir string, dst Sink) (int, error) {
	matches, err := filepath.Glob(filepath.Join(dir, spoolPattern))
	if err != nil {
		return 0, fmt.Errorf("扫描降级临时文件: %w", err)
	}
	sort.Strings(matches)
	n := 0
	for _, path := range matches {
		records, err := readJSONL(path)
		if err != nil {
			return n, fmt.Errorf("读取 %s: %w", path, err)
		}
		for _, rec := range records {
			if err := dst.Append(rec); err != nil {
				// 回灌失败：保留临时文件，下次再试。
				return n, fmt.Errorf("回灌 %s 到主审计槽: %w", path, err)
			}
			n++
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return n, fmt.Errorf("删除已回灌临时文件 %s: %w", path, err)
		}
	}
	return n, nil
}

// readJSONL 读取一个 JSONL 文件，跳过空行。
func readJSONL(path string) ([]*Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var records []*Record
	sc := bufio.NewScanner(f)
	// 审计行可能含较长 Extra，放宽单行上限到 1 MiB。
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		rec := &Record{}
		if err := json.Unmarshal(line, rec); err != nil {
			return nil, fmt.Errorf("第 %d 行解析失败: %w", lineNo, err)
		}
		records = append(records, rec)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return records, nil
}
