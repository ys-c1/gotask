// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/downstream"
	"gotask/internal/dag"
	"gotask/internal/flow"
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

	// 并发度与下游配额联动。
	Limiter   = flow.Limiter
	Window    = flow.Window
	TimeTable = flow.TimeTable

	// 下游限流仿真。
	SimConfig = downstream.Config
	Metrics   = downstream.Metrics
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

// EffectiveConcurrency 是联动规则：有效并发度 = min(worker 数, 下游配额)。
func EffectiveConcurrency(workers, quota int) (int, error) {
	return flow.Effective(workers, quota)
}

// NewLimiter 建并发限流器，初始并发度即按下游配额联动。
func NewLimiter(workers, quota int) (*Limiter, error) { return flow.New(workers, quota) }

// NewTimeTable 建按时段变化的配额表；period>0 表示按该周期循环。
func NewTimeTable(windows []Window, period int) (*TimeTable, error) {
	return flow.NewTimeTable(windows, period)
}

// RunSimulation 跑一次下游限流离散事件仿真。
func RunSimulation(c SimConfig) Metrics { return downstream.Run(c) }

// CompareLinkage 用同一条到达流对比联动与不联动两版。
func CompareLinkage(c SimConfig) (linked, unlinked Metrics) {
	return downstream.Compare(c)
}
