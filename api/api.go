// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/outbox"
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

	Effect        = outbox.Effect
	Outbox        = outbox.Outbox
	OutboxRule    = outbox.Rule
	OutboxOptions = outbox.Options
	DeferredFn    = outbox.DeferredFn
	StepExecutor  = outbox.Executor
	Sink          = outbox.Sink
	FlushResult   = outbox.FlushResult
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

// OpenOutbox 打开（或新建）落盘发件箱，重启后自动加载未提交的副作用。
func OpenOutbox(path string, o OutboxOptions) (*Outbox, error) {
	return outbox.Open(path, o)
}

// NewExecutor 建两阶段执行器：步骤重试成功后才把副作用落盘。
func NewExecutor(box *Outbox, rules OutboxRule, delays []int, ok retry.Recoverable) (*StepExecutor, error) {
	return outbox.NewExecutor(box, rules, delays, ok)
}
