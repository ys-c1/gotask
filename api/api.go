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

	ReplayRule       = replay.Rule
	ReplayMessage    = replay.Message
	ReplayGroup      = replay.Group
	ReplayPlan       = replay.Plan
	ReplayCheckpoint = replay.Checkpoint
	ReplayReport     = replay.Report
	ReplayOptions    = replay.Options
	ReplaySimResult  = replay.SimResult
	ReplayWorkload   = replay.Workload
)

// 重放规则。
const (
	ReplayByEnqueue          = replay.ByEnqueue
	ReplayByBusinessTime     = replay.ByBusinessTime
	ReplayByBusinessTimeTopo = replay.ByBusinessTimeTopo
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

// BuildReplay 构建死信重放计划。
func BuildReplay(rule ReplayRule, groups []ReplayGroup, msgs []ReplayMessage) (*ReplayPlan, error) {
	return replay.Build(rule, groups, msgs)
}

// SampleReplayWorkload 生成两千条级的对照数据。
func SampleReplayWorkload(total, latePct int) ReplayWorkload {
	return replay.SampleWorkload(total, latePct)
}

// SimulateReplay 仿真某条线性化顺序的成功率。
func SimulateReplay(p *ReplayPlan, order []ReplayMessage) ReplaySimResult {
	return replay.Simulate(p, order)
}
