package retention

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
)

// Location 标记结果当前所在层级。
type Location string

const (
	// LocHot 仅在热结果表。
	LocHot Location = "hot"
	// LocCold 已搬迁冷存储（热副本可能仍保留至热 TTL 到期）。
	LocCold Location = "cold"
)

// ResultRecord 是结果表中的一行：一个 Run 的任务结果。
//
// 复盘关联键：BatchID（批次号，冷索引按它查询）+ RunID（执行实例）。
// 保留锚点统一为 FinishedAt（天），过期时间由 Policy 的有效 TTL 推导，
// 不在记录里散落各自的 expires_at，避免两版策略各算各的。
type ResultRecord struct {
	BatchID    string
	RunID      string
	Task       string
	Status     Status
	FinishedAt int
	Payload    []byte
	Checksum   string // Payload 的 sha256，搬迁幂等去重与冲突判定用
	Location   Location
	ColdKey    string
	ArchivedAt int
}

// NewResult 构造结果记录并计算校验和。
func NewResult(batchID, runID, task string, status Status, finishedAt int, payload []byte) *ResultRecord {
	r := &ResultRecord{
		BatchID:    batchID,
		RunID:      runID,
		Task:       task,
		Status:     status,
		FinishedAt: finishedAt,
		Payload:    append([]byte(nil), payload...),
		Location:   LocHot,
	}
	r.Checksum = Checksum(payload)
	return r
}

// Checksum 返回数据的 sha256 十六进制摘要。
func Checksum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ResultTable 是热结果表的内存实现（生产可替换为 SQL 结果表）。
// 以 RunID 为主键；同一 Run 只有一行。
type ResultTable struct {
	rows map[string]*ResultRecord
}

// NewResultTable 建空结果表。
func NewResultTable() *ResultTable {
	return &ResultTable{rows: map[string]*ResultRecord{}}
}

// Put 写入/覆盖一行结果。RunID 重复时覆盖为新记录（结果本身不可变，
// 正常流程不会发生；搬迁幂等由 Archiver + 冷存储确定性键保证，不靠这里）。
func (t *ResultTable) Put(r *ResultRecord) {
	if r == nil || r.RunID == "" {
		return
	}
	cp := *r
	cp.Payload = append([]byte(nil), r.Payload...)
	t.rows[r.RunID] = &cp
}

// Get 按 RunID 取结果。
func (t *ResultTable) Get(runID string) (*ResultRecord, bool) {
	r, ok := t.rows[runID]
	return r, ok
}

// Delete 删除一行，返回是否存在。
func (t *ResultTable) Delete(runID string) bool {
	if _, ok := t.rows[runID]; !ok {
		return false
	}
	delete(t.rows, runID)
	return true
}

// Len 返回行数。
func (t *ResultTable) Len() int { return len(t.rows) }

// All 返回全部结果，按 (BatchID, RunID) 排序，保证审计与测试确定性。
func (t *ResultTable) All() []*ResultRecord {
	out := make([]*ResultRecord, 0, len(t.rows))
	for _, r := range t.rows {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].BatchID != out[j].BatchID {
			return out[i].BatchID < out[j].BatchID
		}
		return out[i].RunID < out[j].RunID
	})
	return out
}

// ByBatch 返回某批次的全部热结果。
func (t *ResultTable) ByBatch(batchID string) []*ResultRecord {
	var out []*ResultRecord
	for _, r := range t.All() {
		if r.BatchID == batchID {
			out = append(out, r)
		}
	}
	return out
}

// LogEntry 是一条执行日志；与结果共享 BatchID/RunID 关联键。
type LogEntry struct {
	BatchID string
	RunID   string
	Seq     int
	At      int // 日志产生天，保留锚点（与结果 FinishedAt 同基准）
	Body    string
}

// LogStore 是日志存储的内存实现，按 RunID 组织。
type LogStore struct {
	entries map[string][]LogEntry
}

// NewLogStore 建空日志库。
func NewLogStore() *LogStore {
	return &LogStore{entries: map[string][]LogEntry{}}
}

// Add 追加一条日志。
func (l *LogStore) Add(e LogEntry) {
	if e.RunID == "" {
		return
	}
	l.entries[e.RunID] = append(l.entries[e.RunID], e)
}

// ForRun 返回某 Run 的全部日志（按 Seq 排序的副本）。
func (l *LogStore) ForRun(runID string) []LogEntry {
	src := l.entries[runID]
	out := make([]LogEntry, len(src))
	copy(out, src)
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

// Len 返回日志条数。
func (l *LogStore) Len() int {
	n := 0
	for _, es := range l.entries {
		n += len(es)
	}
	return n
}

// purgeRun 重建某 Run 的日志切片，保留 keep 中下标对应的条目。
func (l *LogStore) purgeRun(runID string, keep func(LogEntry) bool) int {
	src := l.entries[runID]
	if len(src) == 0 {
		return 0
	}
	kept := src[:0]
	removed := 0
	for _, e := range src {
		if keep(e) {
			kept = append(kept, e)
		} else {
			removed++
		}
	}
	if len(kept) == 0 {
		delete(l.entries, runID)
	} else {
		l.entries[runID] = kept
	}
	return removed
}
