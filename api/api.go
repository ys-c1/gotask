// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/priority"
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

	// 优先级老化调度。
	AgingItem     = priority.Item
	AgingConfig   = priority.Config
	PriorityQueue = priority.Queue
	AgingMonitor  = priority.Monitor
	AgingAlert    = priority.Alert
	AgingStats    = priority.ClassStats
	AgingSpec     = priority.Spec
	AgingResult   = priority.Result
	AgingSweepRow = priority.SweepRow
	AgingRange    = priority.RangeReport
	AgingCapDemo  = priority.CapDemoRow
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

// DefaultAgingSpec 返回老化对照仿真的标定 workload（一天、高低两档）。
func DefaultAgingSpec() AgingSpec { return priority.DefaultSpec() }

// NewPriorityQueue 建带老化与上限的优先级队列。
func NewPriorityQueue(cfg AgingConfig) *PriorityQueue { return priority.New(cfg) }

// CeilingAgingConfig 构造“老化到最高优先级档即封顶”的配置。
func CeilingAgingConfig(alpha float64, highPrio int) AgingConfig {
	return priority.CeilingConfig(alpha, highPrio)
}

// RunAgingSimulation 用给定配置跑一次标定场景仿真。
func RunAgingSimulation(s AgingSpec, cfg AgingConfig) *AgingResult {
	return priority.Run(s, cfg)
}

// AgingSweep 对一组老化系数跑对照扫描；capped=true 使用天花板封顶。
func AgingSweep(s AgingSpec, alphas []float64, capped bool) []AgingSweepRow {
	return priority.Sweep(s, alphas, capped)
}

// AnalyzeAgingRange 按低优饥饿/高优延迟两条预算推导系数可行区间与两端行。
func AnalyzeAgingRange(s AgingSpec, alphas []float64, lowStarveBudget, highBreachBudget, alphaRec float64) *AgingRange {
	return priority.Analyze(s, alphas, lowStarveBudget, highBreachBudget, alphaRec)
}

// NewAgingMonitor 建饥饿检测监控器；starveThreshold 为饥饿秒数，cooldownSec 为同组告警冷却。
func NewAgingMonitor(starveThreshold, cooldownSec int) *AgingMonitor {
	return priority.NewMonitor(starveThreshold, cooldownSec)
}

// AgingCapDemoRows 演示有帽/无帽老化在“古老低优 vs 全新高优”场景下的裁决差异。
func AgingCapDemoRows(alpha float64, waitedSec int) []AgingCapDemo {
	return priority.CapDemo(alpha, waitedSec)
}
