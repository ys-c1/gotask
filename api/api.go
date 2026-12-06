// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/comp"
	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/orch"
	"gotask/internal/retry"
	"gotask/internal/schedule"
)

// 类型别名。
type (
	Step     = model.Step
	Run      = model.Run
	Plan     = model.Plan
	Gate     = model.Gate
	Graph    = dag.Graph
	Budget   = retry.Budget
	Machine  = gate.Machine
	Strategy = orch.Strategy
	Recovery = orch.Result
	Stock    = comp.Stock
)

// 失败恢复策略。先补偿后重试是推荐策略。
var (
	CompensateFull      = orch.Full
	RetryOnly           = orch.RetryOnly
	CompensateThenRetry = orch.CompensateThenRetry
)

// Recover 规划一次失败恢复：先逆序补偿已成功且不可重入的步骤，再重试失败步。
// orderOK 为 false 时模拟顺序颠倒，返回 ErrReversedOrder。
func Recover(g *Graph, done []string, failed string, s Strategy, orderOK bool) (Recovery, error) {
	return orch.Recover(g, done, failed, s, orderOK)
}

// NewStock 建带原始值台账的库存，补偿按原始值恢复。
func NewStock(initial map[string]int) *Stock { return comp.NewStock(initial) }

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
