package overload

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// DropRecord 是一次丢弃的完整可回放记录。丢弃发生时事件快照与裁决上下文
// 一并落盘；事后即使内存队列与仿真状态都已消失，仍能凭它重放“丢得对不对”。
type DropRecord struct {
	// Seq 是全局递增序号，保证回放顺序与发生顺序一致。
	Seq int `json:"seq"`
	// At 是丢弃发生的 tick。
	At int `json:"at"`
	// Mode 是产生该记录的策略版本，用于区分基线与新版。
	Mode Mode `json:"mode"`
	// PolicyVersion 是策略/参数版本标记，回放时可据此核对阈值配置。
	PolicyVersion string `json:"policy_version"`
	// Reason 是丢弃原因。
	Reason DropReason `json:"reason"`
	// Event 是被丢弃事件的完整快照（若是淘汰队首项，这里是受害者本身）。
	Event Event `json:"event"`
	// ReplacementID 在价值感知淘汰时记录顶替者 ID（高价值新事件）；
	// 尾丢/超时丢弃为空。
	ReplacementID string `json:"replacement_id,omitempty"`
	// QueueLenBefore 是裁决前主队列长度。
	QueueLenBefore int `json:"queue_len_before"`
	// BlockTicks 是该事件在反压中实际阻塞的 tick 数（非反压路径为 0）。
	BlockTicks int `json:"block_ticks"`
	// Grade 是丢弃/裁决时源所处的反压档（0=未限速，越界=区间外丢弃区）。
	Grade int `json:"grade"`
	// Thresholds 是裁决所用阈值快照。
	SoftTicks int `json:"soft_ticks"`
	HardTicks int `json:"hard_ticks"`

	// ---- 回放判定字段（Replay 时填充，落盘时可为零值）----
	// Verdict 是回放结论：correct=丢对（低真实价值/过期/预算耗尽且无更高价值候选），
	// mis=丢错（事后确认的高价值事件被丢）。
	Verdict string `json:"verdict,omitempty"`
	// ReplayNote 是判定依据的人读说明。
	ReplayNote string `json:"replay_note,omitempty"`
}

// 回放结论常量。
const (
	VerdictCorrect = "correct"
	VerdictMisDrop = "mis"
)

// Sink 是丢弃记录落盘目标。实现需并发安全（仿真单线程，生产实现可加锁）。
type Sink interface {
	Append(rec *DropRecord) error
}

// MemorySink 是内存记录槽，用于测试与并排核对。
type MemorySink struct {
	mu      sync.Mutex
	records []*DropRecord
}

// NewMemorySink 建内存槽。
func NewMemorySink() *MemorySink { return &MemorySink{} }

// Append 复制记录后保存，避免调用方后续修改影响槽内数据。
func (m *MemorySink) Append(rec *DropRecord) error {
	if rec == nil {
		return fmt.Errorf("overload: 空丢弃记录")
	}
	cp := *rec
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records = append(m.records, &cp)
	return nil
}

// All 返回全部记录的副本（按写入顺序）。
func (m *MemorySink) All() []*DropRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*DropRecord, len(m.records))
	for i, r := range m.records {
		cp := *r
		out[i] = &cp
	}
	return out
}

// Len 返回记录数。
func (m *MemorySink) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.records)
}

// JSONLSink 是 append-only 的 JSONL 丢弃日志：每行一条 DropRecord。
// 这是“丢弃记录要能回放”的持久化载体，可用 ReadJSONL 逐行读回。
type JSONLSink struct {
	mu   sync.Mutex
	path string
	f    *os.File
}

// NewJSONLSink 以追加模式打开（必要时创建）JSONL 文件，并确保目录存在。
func NewJSONLSink(path string) (*JSONLSink, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("创建丢弃日志目录 %s: %w", dir, err)
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("打开丢弃日志 %s: %w", path, err)
	}
	return &JSONLSink{path: path, f: f}, nil
}

// Path 返回日志路径。
func (s *JSONLSink) Path() string { return s.path }

// Append 序列化一行并写入。
func (s *JSONLSink) Append(rec *DropRecord) error {
	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("序列化丢弃记录: %w", err)
	}
	line = append(line, '\n')
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.f.Write(line); err != nil {
		return fmt.Errorf("写丢弃日志 %s: %w", s.path, err)
	}
	return nil
}

// Sync 刷盘（崩溃前保证记录落盘时调用）。
func (s *JSONLSink) Sync() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.f.Sync()
}

// Close 关闭文件。
func (s *JSONLSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.f.Close()
}

// ReadJSONL 从 JSONL 文件读回全部记录；空行跳过，坏行报错并带行号。
func ReadJSONL(path string) ([]*DropRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("读取丢弃日志 %s: %w", path, err)
	}
	defer f.Close()
	var out []*DropRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := sc.Bytes()
		if len(line) == 0 || len(string(line)) == 0 {
			continue
		}
		var rec DropRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return nil, fmt.Errorf("%s 第 %d 行不是合法记录: %w", path, lineNo, err)
		}
		r := rec
		out = append(out, &r)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("扫描 %s: %w", path, err)
	}
	return out, nil
}

// ReplayReport 是回放核对结果。
type ReplayReport struct {
	Total      int            `json:"total"`
	Correct    int            `json:"correct"`
	MisDrop    int            `json:"mis_drop"`
	MisShare   float64        `json:"mis_share"` // MisDrop / Total
	ByReason   map[string]int `json:"by_reason"`
	MisIDs     []string       `json:"mis_ids"`
	CorrectIDs []string       `json:"correct_ids"`
	Records    []*DropRecord  `json:"-"`
}

// Replay 对一组丢弃记录做事后判定，就地填充 Verdict/ReplayNote 并返回汇总。
//
// 判定依据是记录内嵌的事件快照（Truth 为事后确认的真实价值）与裁决上下文：
//   - 事件 Truth 为高价值却被丢           -> mis（丢错，事故同类）；
//   - 旧版尾丢遇到低/中真实价值           -> correct（时间策略下虽粗糙，
//     但这条本身不是高价值损失）；
//   - 新版价值感知淘汰/不可降速溢出       -> 受害者本就是规则选出的最弱者，
//     若 Truth 非高则 correct；若记录显示高价值被价值规则选中（理论上不应
//     发生），仍判 mis 并在 Note 里标出规则漏洞；
//   - 反压超时丢弃                        -> 阻塞预算耗尽后的规则内丢弃，
//     低价值 correct；高价值判 mis（说明阈值上沿太紧，需看 Sweep 调区间）。
func Replay(records []*DropRecord) *ReplayReport {
	rep := &ReplayReport{
		ByReason:   map[string]int{},
		MisIDs:     []string{},
		CorrectIDs: []string{},
	}
	for _, r := range records {
		rep.Total++
		rep.ByReason[string(r.Reason)]++
		e := r.Event
		switch {
		case e.TruthHigh():
			r.Verdict = VerdictMisDrop
			r.ReplayNote = fmt.Sprintf(
				"事后确认高价值事件 %s（value=%d truth=%d）在 %s 下被丢，at=%d block=%d",
				e.ID, e.Value, e.Truth, r.Reason, r.At, r.BlockTicks)
			rep.MisDrop++
			rep.MisIDs = append(rep.MisIDs, e.ID)
		default:
			r.Verdict = VerdictCorrect
			r.ReplayNote = fmt.Sprintf(
				"真实价值档=%d 的事件 %s 被丢（reason=%s），属规则内可接受损失",
				e.Truth, e.ID, r.Reason)
			rep.Correct++
			rep.CorrectIDs = append(rep.CorrectIDs, e.ID)
		}
	}
	if rep.Total > 0 {
		rep.MisShare = float64(rep.MisDrop) / float64(rep.Total)
	}
	rep.Records = records
	return rep
}

// WriteReplayJSON 把回放汇总（不含逐条记录的冗余副本）写成 JSON 文件。
func WriteReplayJSON(path string, rep *ReplayReport) error {
	type summary struct {
		Total    int            `json:"total"`
		Correct  int            `json:"correct"`
		MisDrop  int            `json:"mis_drop"`
		MisShare float64        `json:"mis_share"`
		ByReason map[string]int `json:"by_reason"`
		MisIDs   []string       `json:"mis_ids"`
		CorrectN int            `json:"correct_ids_count"`
	}
	s := summary{
		Total: rep.Total, Correct: rep.Correct, MisDrop: rep.MisDrop,
		MisShare: rep.MisShare, ByReason: rep.ByReason, MisIDs: rep.MisIDs,
		CorrectN: len(rep.CorrectIDs),
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// SortRecordsBySeq 按序号排序（读回文件通常已有序，提供给外部拼装场景）。
func SortRecordsBySeq(rs []*DropRecord) {
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].Seq < rs[j].Seq })
}
