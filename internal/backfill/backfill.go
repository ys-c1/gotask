// Package backfill 规划停机后的补跑轮次。
//
// 事故背景：停机六小时之后调度队列重来，旧实现按 schedule.Missed 把错过的
// 轮次一次性全量补齐。补跑量于是与停机时长成正比——停机越久，恢复期间
// 下游被占满的时间越长，最新一轮数据的等待也越久；但补跑量又不能砍得太狠，
// 否则每业务日会留下大量没有执行的数据缺口。两个目标互相拉扯，答案不是
// “补或不补”，而是一个可以核对的补跑上限区间。
//
// 本包的职责：
//
//   - Split 把错过的轮次按业务日切分，跨业务日的轮次拆成独立批次，绝不
//     合并成一次补跑；
//   - 上限按“业务日”单个批次生效（model.Plan.MaxRun），每个业务日各自
//     截断，缺口按业务日独立暴露；
//   - 每个 Batch 显式给出 Missed / Backfill / Skipped，Ledger 再记录实际
//     补完的轮次，Reconcile 用计划对账本，缺口与“账目解释不了的缺口”分别可见；
//   - 上限区间由 RangeConfig.Bounds 推导（见 sim.go），两端的下游压力与
//     数据完整性由 Endpoints 核对（见 sim.go / cmd/backfillsim）。
//
// 补跑策略假设每一轮是独立的业务分区（小时/天分区，轮与轮之间没有执行期
// 依赖），因此同一业务日内被上限截断时保留“最近的 C 轮”，让恢复后的数据
// 尽量新鲜；被放弃的是该业务日靠前的轮次，形成一段连续、可对账的缺口。
package backfill

import (
	"fmt"
	"time"

	"gotask/internal/model"
	"gotask/internal/schedule"
)

// DayLength 是一个标准业务日的长度（秒）。业务日长度可由调用方按夏令时/
// 业务时区自行传入，这里只给默认值。
const DayLength = 86400

// Batch 是一个业务日的补跑计划。
//
// Missed 是该业务日错过的轮次总数；Backfill 是上限约束后实际安排补跑的轮次；
// Skipped 是 Missed-Backfill，即因上限被放弃（数据将出现缺口）的轮次。
// Rounds 是补跑轮次的触发时刻（升序），最多 Backfill 个；被放弃的是该业务日
// 最早的 Skipped 轮，Rounds 保留最近的 Backfill 轮。
type Batch struct {
	DayKey   string // 业务日键，如 "2026-12-06"（按 UTC 格式化）
	DayIndex int    // 业务日序号，相对 dayStart 的整数天，用于排序
	Rounds   []int  // 实际补跑轮次的触发时刻（秒，升序）
	Missed   int    // 该业务日错过轮次
	Cap      int    // 生效的每业务日上限；0 表示不限
	Backfill int    // 实际补跑轮次
	Skipped  int    // 因上限放弃的轮次
}

// Complete 报告该业务日是否没有因上限产生缺口。
func (b Batch) Complete() bool { return b.Backfill == b.Missed }

// ValidateDay 校验业务日参数。
func ValidateDay(dayLen int) error {
	if dayLen <= 0 {
		return fmt.Errorf("%w: 业务日长度必须为正", model.ErrBadOption)
	}
	return nil
}

// floorDiv 是向下取整的整数除法，保证业务日边界两侧序号连续。
func floorDiv(a, b int) int {
	q := a / b
	if a%b < 0 {
		q--
	}
	return q
}

// dayIndex 返回时刻 at 所属业务日序号（业务日从 dayStart 起算，长度 dayLen）。
func dayIndex(at, dayStart, dayLen int) int {
	return floorDiv(at-dayStart, dayLen)
}

// dayStartOf 返回序号 idx 业务日的起点时刻。
func dayStartOf(idx, dayStart, dayLen int) int {
	return dayStart + idx*dayLen
}

// DayKey 返回时刻 at 所属业务日的日期键（UTC）。dayStart 是某个业务日的
// 起点（例如 dayStart 取每天 06:00 对应的时间戳，即表示业务日在 06:00 切换）。
func DayKey(at, dayStart, dayLen int) string {
	start := dayStartOf(dayIndex(at, dayStart, dayLen), dayStart, dayLen)
	return time.Unix(int64(start), 0).UTC().Format("2006-01-02")
}

// newBatch 建一个空的业务日批次。
func newBatch(at, dayStart, dayLen, cap int) Batch {
	idx := dayIndex(at, dayStart, dayLen)
	return Batch{
		DayKey:   DayKey(at, dayStart, dayLen),
		DayIndex: idx,
		Cap:      cap,
	}
}

// trim 应用每业务日上限：保留该业务日最近的 cap 轮（cap<=0 表示不限）。
// 保留最近的轮次是为了让恢复后的数据尽量新；被放弃的是业务日靠前的轮次，
// 形成一段连续缺口，Ledger 里能按业务日精确对上。
func (b *Batch) trim(cap int) {
	b.Cap = cap
	if cap <= 0 || len(b.Rounds) <= cap {
		b.Backfill = len(b.Rounds)
		b.Skipped = 0
		return
	}
	drop := len(b.Rounds) - cap
	b.Rounds = append([]int(nil), b.Rounds[drop:]...)
	b.Backfill = cap
	b.Skipped = drop
}

// add 往批次里追加一轮。
func (b *Batch) add(at int) { b.Rounds = append(b.Rounds, at) }

// Split 把 lastRun 之后、now 之前的错过轮次按业务日切分，并按每业务日上限
// p.MaxRun 安排补跑（p.MaxRun<=0 表示不限，与 schedule.Plan 的语义一致）。
// p.Catch=false 时不补跑历史轮次，返回空批次；p.MaxRun<0 视为非法配置。
//
// 上限按业务日分别生效，而不是全局：跨两个业务日的 24 小时停机最多补
// 2×MaxRun 轮，但每一天的缺口独立可见、独立对账。批次按时间升序返回，
// 相邻两个批次的 DayIndex 必不相同——跨日的轮次不会被合并成一次补跑。
func Split(p model.Plan, lastRun, now, dayStart, dayLen int) ([]Batch, error) {
	if err := ValidateDay(dayLen); err != nil {
		return nil, err
	}
	if p.Every <= 0 {
		return nil, fmt.Errorf("%w: 调度周期必须为正", model.ErrBadOption)
	}
	if p.MaxRun < 0 {
		return nil, fmt.Errorf("%w: 补跑上限不能为负", model.ErrBadOption)
	}
	if !p.Catch {
		return nil, nil
	}
	m := schedule.Missed(lastRun, now, p.Every)
	if m <= 0 {
		return nil, nil
	}

	var batches []Batch
	for i := 1; i <= m; i++ {
		at := lastRun + i*p.Every
		di := dayIndex(at, dayStart, dayLen)
		if n := len(batches); n == 0 || batches[n-1].DayIndex != di {
			batches = append(batches, newBatch(at, dayStart, dayLen, p.MaxRun))
		}
		b := &batches[len(batches)-1]
		b.add(at)
		b.Missed++
	}
	for i := range batches {
		batches[i].trim(p.MaxRun)
	}
	return batches, nil
}

// LastOnly 只补最后一轮：给“全量补齐 vs 只补最后一轮”的对照提供一个基线。
// 它不看 p.Catch，也不看 p.MaxRun，总是只保留 now 之前最近的一轮（其所属
// 业务日）。没有错过轮次时返回空。
//
// 注意：只补最后一轮不是合法的生产策略（错过轮次全部成为缺口），它只用于
// 测量补跑量对下游堆积时长的影响；返回的批次仍如实记录 Missed 与 Skipped，
// 以便和全量补齐在同一口径下比较完整性。
func LastOnly(p model.Plan, lastRun, now, dayStart, dayLen int) ([]Batch, error) {
	if err := ValidateDay(dayLen); err != nil {
		return nil, err
	}
	if p.Every <= 0 {
		return nil, fmt.Errorf("%w: 调度周期必须为正", model.ErrBadOption)
	}
	m := schedule.Missed(lastRun, now, p.Every)
	if m <= 0 {
		return nil, nil
	}
	at := lastRun + m*p.Every
	b := newBatch(at, dayStart, dayLen, 0)
	b.add(at)
	b.Missed = m
	b.Backfill = 1
	b.Skipped = m - 1
	return []Batch{b}, nil
}

// NextAt 返回补跑结束后下一次正常触发时刻。补跑期间调度从最新一轮之后
// 继续，而不是回退到最老一轮；下界仍由 schedule.NextAt 统一给出。
func NextAt(p model.Plan, lastRun, now int) int {
	if now < lastRun {
		return schedule.NextAt(lastRun, p.Every)
	}
	return schedule.NextAt(now, p.Every)
}
