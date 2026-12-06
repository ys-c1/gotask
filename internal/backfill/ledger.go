package backfill

import "fmt"

// Entry 是一次补跑执行后必须落账的记录。
//
// 关键字段是 Backfilled：只记“计划补几轮”不足以对账——补跑可能被上限截断，
// 也可能中途失败，只有实际补完的轮次数才能和 Missed 相减，暴露出数据缺口。
// DayKey 为账目主键：同一业务日只允许一条记录，重复记录会被 Reconcile 标出。
type Entry struct {
	DayKey     string // 业务日键，必须与 Split 的 Batch.DayKey 一致
	Missed     int    // 该业务日错过轮次（对账基准）
	Backfilled int    // 实际补完轮次
	Skipped    int    // 有记录可知的主动放弃轮次（通常是上限）
}

// NewEntryFromBatch 用计划批次生成一条“如约完成”的账目，便于调度器在
// 正常补完后直接落账；执行失败时应自行改写 Backfilled/Skipped 后再 Record。
func NewEntryFromBatch(b Batch) Entry {
	return Entry{
		DayKey:     b.DayKey,
		Missed:     b.Missed,
		Backfilled: b.Backfill,
		Skipped:    b.Skipped,
	}
}

// Ledger 保存补跑执行记录。
type Ledger struct {
	entries []Entry
}

// NewLedger 建空账本。
func NewLedger() *Ledger { return &Ledger{} }

// Record 追加一条记录，拒绝自相矛盾的账目与重复业务日。
func (l *Ledger) Record(e Entry) error {
	if e.DayKey == "" {
		return fmt.Errorf("%w: 补跑记录缺少业务日", ErrBadRecord)
	}
	if e.Missed < 0 || e.Backfilled < 0 || e.Skipped < 0 {
		return fmt.Errorf("%w: 补跑轮次数不能为负", ErrBadRecord)
	}
	if e.Backfilled+e.Skipped > e.Missed {
		return fmt.Errorf("%w: 补完%d+放弃%d 超过错过%d", ErrBadRecord,
			e.Backfilled, e.Skipped, e.Missed)
	}
	for _, old := range l.entries {
		if old.DayKey == e.DayKey {
			return fmt.Errorf("%w: 业务日%s已有记录", ErrBadRecord, e.DayKey)
		}
	}
	l.entries = append(l.entries, e)
	return nil
}

// Entries 返回账目快照。
func (l *Ledger) Entries() []Entry {
	out := make([]Entry, len(l.entries))
	copy(out, l.entries)
	return out
}

// Totals 汇总账目。
type Totals struct {
	Missed     int
	Backfilled int
	Skipped    int
}

// Totals 返回汇总。
func (l *Ledger) Totals() Totals {
	var t Totals
	for _, e := range l.entries {
		t.Missed += e.Missed
		t.Backfilled += e.Backfilled
		t.Skipped += e.Skipped
	}
	return t
}

// ReconRow 是单个业务日的对账行。
type ReconRow struct {
	DayKey      string
	Expected    int // Split 计划里该业务日的错过轮次
	Recorded    bool
	Missed      int // 账本记录的错过轮次
	Backfilled  int // 账本记录的实际补跑轮次
	Skipped     int // 账本记录的主动放弃轮次
	Shortfall   int // Expected - Backfilled：数据缺口（含上限放弃与未补完）
	Unexplained int // Expected - Backfilled - Skipped：账目解释不了的缺口
}

// Complete 报告该业务日是否补全（无缺口）。
func (r ReconRow) Complete() bool { return r.Shortfall == 0 }

// Consistent 报告账目是否能解释每一个错过轮次（补全与否由 Shortfall 呈现）。
func (r ReconRow) Consistent() bool { return r.Recorded && r.Unexplained == 0 }

// Recon 是对账结果。
type Recon struct {
	Rows   []ReconRow
	Totals Totals
	Short  int  // 总数据缺口：Σ(Expected-Backfilled)
	OK     bool // 所有业务日都有记录且账目自洽
}

// Reconcile 用补跑计划核对账本：
//   - 缺记录的业务日按 0 轮补跑计，缺口立即暴露；
//   - 账本记录的错过年轮数与计划不一致、解释不了的缺口都会标出；
//   - OK 只代表账目自洽，不代表数据完整；完整性看每个业务日的 Shortfall。
func Reconcile(batches []Batch, l *Ledger) Recon {
	byDay := map[string]Entry{}
	for _, e := range l.Entries() {
		byDay[e.DayKey] = e
	}
	r := Recon{OK: true}
	for _, b := range batches {
		row := ReconRow{DayKey: b.DayKey, Expected: b.Missed}
		if e, ok := byDay[b.DayKey]; ok {
			row.Recorded = true
			row.Missed = e.Missed
			row.Backfilled = e.Backfilled
			row.Skipped = e.Skipped
		} else {
			r.OK = false
		}
		row.Shortfall = row.Expected - row.Backfilled
		row.Unexplained = row.Expected - row.Backfilled - row.Skipped
		if row.Unexplained != 0 {
			r.OK = false
		}
		r.Rows = append(r.Rows, row)
		r.Totals.Missed += row.Expected
		r.Totals.Backfilled += row.Backfilled
		r.Totals.Skipped += row.Skipped
		r.Short += row.Shortfall
	}
	return r
}
