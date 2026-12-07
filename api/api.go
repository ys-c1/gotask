// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/replay"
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

	// 重放标记与分流
	Reentrancy = model.Reentrancy
	StepClass  = model.StepClass
	StepState  = replay.StepState
	Route      = replay.Route
	Planner    = replay.Planner
	Ledger     = replay.Ledger
	SimConfig  = replay.SimConfig
	SimResult  = replay.SimResult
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

// 可重入声明常量别名。
const (
	ReentrantUnknown = model.ReentrantUnknown
	Reentrant        = model.Reentrant
	NonReentrant     = model.NonReentrant

	ClassPure = model.ClassPure
	ClassScan = model.ClassScan
	ClassFund = model.ClassFund

	RouteReplay    = replay.RouteReplay
	RouteSkip      = replay.RouteSkip
	RouteDeadLetter = replay.RouteDeadLetter

	StateSucceeded = replay.StateSucceeded
	StateAttempted = replay.StateAttempted
	StateNotStarted = replay.StateNotStarted
)

// NewPlanner 建重放规划器（扫表类与资金类策略相互独立）。
func NewPlanner() *Planner { return replay.NewPlanner() }

// MustIdempotent 返回必须携带幂等键才能重放的步骤登记。
func MustIdempotent() []replay.CatalogEntry { return replay.MustIdempotent() }
