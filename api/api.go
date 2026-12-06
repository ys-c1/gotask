// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/backfill"
	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/retry"
	"gotask/internal/schedule"
)

// 类型别名。
type (
	Step           = model.Step
	Run            = model.Run
	Plan           = model.Plan
	Gate           = model.Gate
	Graph          = dag.Graph
	Budget         = retry.Budget
	Machine        = gate.Machine
	BackfillBatch  = backfill.Batch
	BackfillLedger = backfill.Ledger
	BackfillEntry  = backfill.Entry
	BackfillRecon  = backfill.Recon
	BackfillRange  = backfill.RangeConfig
)

// Options 是所有可调参数的唯一入口。
type Options struct {
	RetryTimes int
	BaseMS     int
	CapMS      int
	Budget     int
}

// DefaultOptions 返回默认参数。
func DefaultOptions() Options {
	return Options{RetryTimes: 3, BaseMS: 200, CapMS: 5000, Budget: 10}
}

// NewGraph 建执行图。
func NewGraph() *Graph { return dag.New() }

// Delays 返回退避序列。
func Delays(o Options) []int { return retry.Delays(o.RetryTimes, o.BaseMS, o.CapMS) }

// NewBudget 建重试预算。
func NewBudget(o Options) *Budget { return retry.NewBudget(o.Budget) }

// ShouldRetry 判断是否再试。
func ShouldRetry(err error, ok retry.Recoverable, b *Budget) bool {
	return retry.ShouldRetry(err, ok, b)
}

// PlanCatchUp 算补跑轮次。
func PlanCatchUp(p Plan, lastRun, now int) int { return schedule.Plan(p, lastRun, now) }

// NewGate 建审批闸门。
func NewGate(g Gate) (*Machine, error) { return gate.New(g) }

// SplitBackfill 把错过轮次按业务日切分并应用每业务日上限 p.MaxRun。
func SplitBackfill(p Plan, lastRun, now, dayStart, dayLen int) ([]BackfillBatch, error) {
	return backfill.Split(p, lastRun, now, dayStart, dayLen)
}

// BackfillBounds 返回补跑上限的可行整数区间与推荐默认值。
func BackfillBounds(c BackfillRange) (lo, hi, rec int, err error) {
	lo, hi, err = c.Bounds()
	if err != nil {
		return 0, 0, 0, err
	}
	rec, err = c.Recommend()
	return lo, hi, rec, err
}

// NewBackfillLedger 建补跑账本。
func NewBackfillLedger() *BackfillLedger { return backfill.NewLedger() }

// RecordBackfill 把“实际补了几轮”落账；用 NewBackfillEntry 可从计划生成条目。
func RecordBackfill(l *BackfillLedger, e BackfillEntry) error { return l.Record(e) }

// NewBackfillEntry 用计划批次生成“如约完成”的账目条目。
func NewBackfillEntry(b BackfillBatch) BackfillEntry { return backfill.NewEntryFromBatch(b) }

// ReconcileBackfill 用补跑计划核对账本，暴露每个业务日的缺口。
func ReconcileBackfill(batches []BackfillBatch, l *BackfillLedger) BackfillRecon {
	return backfill.Reconcile(batches, l)
}

// DefaultBackfillRange 返回补跑上限推导的标定参数。
func DefaultBackfillRange() BackfillRange { return backfill.DefaultRangeConfig() }

// BackfillAblation 返回“全量补齐 vs 只补最后一轮”的对照。
func BackfillAblation() []backfill.AblationRow { return backfill.Ablation() }

// BackfillEndpoints 返回上限区间两端在同一组停机情景下的压力与完整性指标。
func BackfillEndpoints(c BackfillRange, scenarios []backfill.Scenario) (*backfill.EndpointCheck, error) {
	return backfill.Endpoints(c, scenarios)
}

// CanonicalOutages 返回核对用的停机情景（6/12/24/48 小时）。
func CanonicalOutages() []backfill.Scenario { return backfill.CanonicalScenarios() }
