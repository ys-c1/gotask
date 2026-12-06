// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/checkpoint"
	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/retry"
	"gotask/internal/schedule"
)

// 类型别名。
type (
	Step        = model.Step
	Run         = model.Run
	Plan        = model.Plan
	Gate        = model.Gate
	Graph       = dag.Graph
	Budget      = retry.Budget
	Machine     = gate.Machine
	Checkpoint  = checkpoint.Checkpoint
	RecoverCon  = checkpoint.Constraints
	DensityPlan = checkpoint.DensityPlan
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

// PickRecovery 按健康、完整度与时效三重条件选最近可用恢复点。
func PickRecovery(points []Checkpoint, con RecoverCon, now int) (Checkpoint, bool) {
	return checkpoint.Pick(points, con, now)
}

// CompareRecovery 对比只看时间与按健康度筛两版选点的残缺、回退差值。
func CompareRecovery(points []Checkpoint, con RecoverCon, now, totalSteps, costPerStep int) checkpoint.Comparison {
	return checkpoint.Compare(points, con, now, totalSteps, costPerStep)
}

// CheckpointDensity 按任务长度动态规划检查点密度。
func CheckpointDensity(taskSteps, baseEvery int) (DensityPlan, error) {
	return checkpoint.Density(taskSteps, baseEvery)
}
