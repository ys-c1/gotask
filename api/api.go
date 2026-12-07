// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/dag"
	"gotask/internal/dataversion"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/retry"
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

	Version        = dataversion.Version
	RollbackWindow = dataversion.RollbackWindow
	Support        = dataversion.Support
	Field          = dataversion.Field
	Registry       = dataversion.Registry
	SizeBreakdown  = dataversion.SizeBreakdown
	RollbackCase   = dataversion.RollbackCase
	RollbackReport = dataversion.RollbackReport
	Job            = dataversion.Job
	VersionQueue   = dataversion.Queue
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

// NewRollbackWindow 建回滚窗口，width 为保留的可回滚次版本数，至少为 1。
func NewRollbackWindow(cur Version, width int) (RollbackWindow, error) {
	return dataversion.NewRollbackWindow(cur, width)
}

// Bidirectional 判定双向兼容：任务与数据都在回滚窗口内即放行，允许旧任务读新数据。
func Bidirectional(task Version, w RollbackWindow, data Version) bool {
	return dataversion.Bidirectional(task, w, data)
}

// NewRegistry 建字段台账，校验废弃→收紧→删除的阶段顺序不可跳。
func NewRegistry(w RollbackWindow, fields []Field) (*Registry, error) {
	return dataversion.NewRegistry(w, fields)
}

// CheckVersion 任务读取数据前查版本窗口：放行/拒绝/等下一轮。
func CheckVersion(task Support, data Version, known []Version) (string, error) {
	return dataversion.Check(task, data, known)
}

// NewVersionQueue 建带版本窗口检查的任务队列。
func NewVersionQueue(support Support, known []Version, maxWait int) (*VersionQueue, error) {
	return dataversion.NewQueue(support, known, maxWait)
}

// SimulateRollback 摊开单向与双向两版，核对回滚受阻占比。
func SimulateRollback(w RollbackWindow, reg *Registry, cases []RollbackCase) RollbackReport {
	return dataversion.Simulate(w, reg, cases)
}
