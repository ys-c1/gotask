// Package progress 持久化分片级回填进度。
//
// 一条记录对应一个分片 [From,To]；只有 State=done 的分片会被续跑逻辑跳过。
// 记录同时带格式版本（Schema）、输入数据版本（Data）和重试次数（Attempts），
// 代码或输入升级后仍能判断旧进度是否可信。
package progress

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"

	"gotask/internal/backfill"
	"gotask/internal/dataversion"
)

// CurrentSchema 是落盘格式的当前版本。升级格式时递增 Minor，破坏性变更递增 Major。
var CurrentSchema = dataversion.Version{Major: 1, Minor: 0}

// State 是分片的处理状态。
type State string

const (
	Done    State = "done"    // 分片已完整处理，可跳过
	Running State = "running" // 正在处理，Cursor 记录分片内已完成的数量
	Failed  State = "failed"  // 已判定失败，不再自动重试
)

var (
	ErrNoSchema      = errors.New("进度记录缺少格式版本")
	ErrNoBatch       = errors.New("进度记录缺少批次号")
	ErrBadRange      = errors.New("进度记录分片区间非法")
	ErrBadState      = errors.New("进度记录状态非法")
	ErrNoDataVersion = errors.New("进度记录缺少数据版本")
	ErrBadCursor     = errors.New("进度记录游标越界")
	ErrBadAttempts   = errors.New("进度记录重试次数非法")
)

// Record 是一条分片进度。字段设计见 README 的“进度字段”一节。
type Record struct {
	Schema    dataversion.Version `json:"schema"`     // 落盘格式版本
	Batch     string              `json:"batch"`      // 批次/任务实例，清理与隔离的最小单位
	From      int                 `json:"shard_from"` // 分片闭区间下界
	To        int                 `json:"shard_to"`   // 分片闭区间上界
	State     State               `json:"state"`      // done/running/failed
	Data      dataversion.Version `json:"data"`       // 处理该分片时的输入数据版本
	Attempts  int                 `json:"attempts"`   // 已消耗的重试次数，重启后不能清零
	Cursor    int                 `json:"cursor"`     // running 状态下分片内已完成的数量
	UpdatedAt int64               `json:"updated_at"` // 最近一次落盘时间，供按时间清理
}

// Span 返回分片包含的最小工作单元数量。
func (r Record) Span() int { return r.To - r.From + 1 }

// Validate 检查续跑所需的必填字段。UpdatedAt 只用于清理与审计，不影响续跑。
func (r Record) Validate() error {
	if r.Schema.Major == 0 {
		return ErrNoSchema
	}
	if r.Batch == "" {
		return ErrNoBatch
	}
	if r.From < 0 || r.To < r.From {
		return fmt.Errorf("%w: [%d,%d]", ErrBadRange, r.From, r.To)
	}
	switch r.State {
	case Done, Running, Failed:
	default:
		return fmt.Errorf("%w: %q", ErrBadState, r.State)
	}
	if r.Data.Major == 0 {
		return ErrNoDataVersion
	}
	if r.Attempts < 0 {
		return ErrBadAttempts
	}
	if r.Cursor < 0 || r.Cursor > r.Span() {
		return fmt.Errorf("%w: %d not in [0,%d]", ErrBadCursor, r.Cursor, r.Span())
	}
	return nil
}

// Key 标识一条记录。
type Key struct {
	Batch string
	From  int
	To    int
}

// Table 是一张按批次存放分片进度的表。
type Table struct {
	records map[Key]Record
}

// NewTable 建空表。
func NewTable() *Table { return &Table{records: map[Key]Record{}} }

// Put 写入或覆盖一条记录。
func (t *Table) Put(r Record) error {
	if err := r.Validate(); err != nil {
		return err
	}
	t.records[Key{Batch: r.Batch, From: r.From, To: r.To}] = r
	return nil
}

// Get 读取一条记录。
func (t *Table) Get(batch string, r backfill.Range) (Record, bool) {
	rec, ok := t.records[Key{Batch: batch, From: r.From, To: r.To}]
	return rec, ok
}

// Len 返回表内记录数。
func (t *Table) Len() int { return len(t.records) }

// DeleteBatch 删除一个批次的全部进度，返回删除条数。
func (t *Table) DeleteBatch(batch string) int {
	n := 0
	for k := range t.records {
		if k.Batch == batch {
			delete(t.records, k)
			n++
		}
	}
	return n
}

// PruneBefore 删除 UpdatedAt 早于 at 的记录，返回删除条数。
// 配合按批次删除，可避免进度表无限增长。
func (t *Table) PruneBefore(at int64) int {
	n := 0
	for k, r := range t.records {
		if r.UpdatedAt < at {
			delete(t.records, k)
			n++
		}
	}
	return n
}

// Batches 返回当前表内出现过的批次号，按字典序排列。
func (t *Table) Batches() []string {
	set := map[string]bool{}
	for k := range t.records {
		set[k.Batch] = true
	}
	out := make([]string, 0, len(set))
	for b := range set {
		out = append(out, b)
	}
	sort.Strings(out)
	return out
}

// All 返回按批次、分片排序后的记录副本。
func (t *Table) All() []Record {
	out := make([]Record, 0, len(t.records))
	for _, r := range t.records {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Batch != out[j].Batch {
			return out[i].Batch < out[j].Batch
		}
		if out[i].From != out[j].From {
			return out[i].From < out[j].From
		}
		return out[i].To < out[j].To
	})
	return out
}

// Completed 返回可安全跳过的分片：
//   - 属于该批次且 State=done；
//   - 记录格式能被当前代码读取（主版本相同，次版本不高于当前）；
//   - 输入数据版本与记录中的数据版本完全一致。
//
// 任一条件不满足都不能跳过，宁可重跑也不能复用可疑进度。
func (t *Table) Completed(batch string, data dataversion.Version) []backfill.Range {
	var out []backfill.Range
	for k, r := range t.records {
		if k.Batch != batch || r.State != Done {
			continue
		}
		if err := r.Validate(); err != nil {
			continue
		}
		if !dataversion.Compatible(CurrentSchema, r.Schema) {
			continue
		}
		if r.Data != data {
			continue
		}
		out = append(out, backfill.Range{From: r.From, To: r.To})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].From != out[j].From {
			return out[i].From < out[j].From
		}
		return out[i].To < out[j].To
	})
	return out
}

// Cursor 返回 running 分片内已完成的工作单元数量；没有记录或记录不可用时返回 0。
func (t *Table) Cursor(batch string, r backfill.Range) int {
	rec, ok := t.Get(batch, r)
	if !ok || rec.State != Running || rec.Cursor < 0 || rec.Cursor > rec.Span() {
		return 0
	}
	return rec.Cursor
}

// Part 是一段仍需重跑的工作。
type Part struct {
	Shard  backfill.Range
	Offset int // 分片内起始偏移，0 表示整片
	Count  int // 需要处理的工作单元数
}

// End 返回分片内结束偏移（不含）。
func (p Part) End() int { return p.Offset + p.Count }

// Resumed 是续跑计算结果。
type Resumed struct {
	Skip      map[backfill.Range]bool // 可跳过的完整分片
	Parts     []Part                  // 仍需处理的部分，按分片顺序
	Work      int                     // 待处理工作单元总数
	Skipped   int                     // 跳过的工作单元总数
	Rechecked []backfill.Range        // 没有可信记录、需要整片重跑的分片
}

// Resume 按分片进度计算续跑范围。跳过条件与 Table.Completed 一致：
// 分片必须 done、记录格式可用、输入数据版本完全一致。
// running 分片按游标从断点继续；failed、缺失、版本不符的分片整片重跑。
func (t *Table) Resume(p *backfill.Plan, batch string, data dataversion.Version) Resumed {
	res := Resumed{Skip: map[backfill.Range]bool{}}
	for _, shard := range p.Chunks() {
		rec, ok := t.Get(batch, shard)
		if !ok {
			span := shard.To - shard.From + 1
			res.Rechecked = append(res.Rechecked, shard)
			res.Parts = append(res.Parts, Part{Shard: shard, Count: span})
			res.Work += span
			continue
		}
		span := shard.To - shard.From + 1
		if rec.State == Done && rec.Schema.Major == CurrentSchema.Major &&
			rec.Schema.Minor <= CurrentSchema.Minor && rec.Data == data {
			res.Skip[shard] = true
			res.Skipped += span
			continue
		}
		if rec.State == Running && rec.Cursor > 0 && rec.Cursor <= span {
			// running 记录同样必须版本可信；不检查会漏掉旧代码写下的半截游标。
			if rec.Schema.Major == CurrentSchema.Major && rec.Schema.Minor <= CurrentSchema.Minor && rec.Data == data {
				done := rec.Cursor
				res.Parts = append(res.Parts, Part{Shard: shard, Offset: done, Count: span - done})
				res.Skipped += done
				res.Work += span - done
				continue
			}
		}
		res.Rechecked = append(res.Rechecked, shard)
		res.Parts = append(res.Parts, Part{Shard: shard, Count: span})
		res.Work += span
	}
	return res
}

type Snapshot struct {
	Schema  dataversion.Version `json:"schema"`
	Records []Record            `json:"records"`
}

// Encode 把整表编码为带格式版本的 JSON。
func (t *Table) Encode() ([]byte, error) {
	snap := Snapshot{Schema: CurrentSchema, Records: t.All()}
	return json.MarshalIndent(snap, "", "  ")
}

// Save 原子地把整表写入 path。
func (t *Table) Save(path string) error {
	data, err := t.Encode()
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadState 是读盘时对格式版本的判定结果。
type LoadState int

const (
	StateCurrent      LoadState = iota // 与当前代码同版本
	StateLegacy                        // 同主版本、次版本更低，可识别并迁移
	StateFuture                        // 同主版本、次版本更高，由新代码写入
	StateIncompatible                  // 主版本不同，不能复用
	StateUnknown                       // 文件里没有格式版本
)

func (s LoadState) String() string {
	switch s {
	case StateCurrent:
		return "current"
	case StateLegacy:
		return "legacy"
	case StateFuture:
		return "future"
	case StateIncompatible:
		return "incompatible"
	case StateUnknown:
		return "unknown"
	default:
		return "invalid"
	}
}

// LoadReport 描述一次读盘对版本兼容性的判断。
type LoadReport struct {
	Schema  dataversion.Version
	State   LoadState
	InFile  int // 文件中的记录数
	Skipped int // 因版本不可信、字段缺失或非法而未载入的记录数
}

// Loaded 返回实际载入的记录数。
func (r LoadReport) Loaded() int { return r.InFile - r.Skipped }

// Usable 表示这些进度能否按保守规则继续使用。
func (r LoadReport) Usable() bool {
	return r.State == StateCurrent || r.State == StateLegacy
}

// DecodeAt 按 current 版本解析进度文件。
//
// 只有 current 与 legacy（同主版本、次版本更低）才载入记录；
// future/incompatible/unknown 一律不信任，返回空表并在报告中标明原因。
// 宁可重跑，也不复用版本不明的进度。
func DecodeAt(data []byte, current dataversion.Version) (*Table, LoadReport, error) {
	var snap Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, LoadReport{}, err
	}
	rep := LoadReport{Schema: snap.Schema, State: classify(snap.Schema, current), InFile: len(snap.Records)}
	t := NewTable()
	if !rep.Usable() {
		rep.Skipped = len(snap.Records)
		return t, rep, nil
	}
	for _, r := range snap.Records {
		rr := r
		// 旧格式可能只在文件头写版本；记录内缺失时沿用文件头。
		if rr.Schema.Major == 0 {
			rr.Schema = snap.Schema
		}
		if err := t.Put(rr); err != nil {
			rep.Skipped++
		}
	}
	return t, rep, nil
}

// Decode 按 CurrentSchema 解析进度文件。
func Decode(data []byte) (*Table, LoadReport, error) {
	return DecodeAt(data, CurrentSchema)
}

// LoadAt 从磁盘读取进度表。
func LoadAt(path string, current dataversion.Version) (*Table, LoadReport, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, LoadReport{}, err
	}
	return DecodeAt(data, current)
}

// Load 从磁盘读取进度表，并按当前格式版本判断兼容性。
func Load(path string) (*Table, LoadReport, error) {
	return LoadAt(path, CurrentSchema)
}

func classify(file, current dataversion.Version) LoadState {
	if file.Major == 0 {
		return StateUnknown
	}
	if file.Major != current.Major {
		return StateIncompatible
	}
	switch {
	case file.Minor < current.Minor:
		return StateLegacy
	case file.Minor > current.Minor:
		return StateFuture
	default:
		return StateCurrent
	}
}
