// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/retry"
	"gotask/internal/rollback"
	"gotask/internal/schedule"
)

// 类型别名。
type (
	Step    = model.Step
	Run     = model.Run
	Plan    = model.Plan
	Gate    = model.Gate
	Graph   = dag.Graph
	Budget  = retry.Budget
	Machine = gate.Machine

	// 迁移回滚点。
	Point                 = rollback.Point
	Batch                 = rollback.Batch
	BatchRef              = rollback.BatchRef
	RollbackLedger        = rollback.Ledger
	RollbackField         = rollback.Field
	RollbackAction        = rollback.Action
	RollbackBatchReport   = rollback.BatchReport
	RollbackCompareReport = rollback.CompareReport
	RollbackExportRow     = rollback.ExportRow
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

// --- 迁移回滚点 ---

// NewRollbackLedger 建回滚点账本。
func NewRollbackLedger() *RollbackLedger { return rollback.NewLedger() }

// RollbackFields 返回回滚点必须记录的字段集合。
func RollbackFields() []RollbackField { return rollback.CapturedFields() }

// CompareRollbackPolicies 把「按批次落点」与「只在结束整体落点」两版摊开核对。
func CompareRollbackPolicies() (withPoints, withoutPoints RollbackCompareReport) {
	return rollback.DefaultDesign().Compare()
}

// ExportRollbackPoints 导出回滚点清单，评审时逐条核对。
func ExportRollbackPoints(l *RollbackLedger) []RollbackExportRow {
	return rollback.Export(l)
}
