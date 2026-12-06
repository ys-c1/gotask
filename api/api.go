// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/merge"
	"gotask/internal/model"
	"gotask/internal/retry"
	"gotask/internal/schedule"
)

// 类型别名。
type (
	Step         = model.Step
	Run          = model.Run
	Plan         = model.Plan
	Gate         = model.Gate
	Graph        = dag.Graph
	Budget       = retry.Budget
	Machine      = gate.Machine
	MergeRule    = merge.Rule
	MergeStatus  = merge.Status
	MergeOutcome = merge.Outcome
	BranchResult = model.BranchResult
	BranchState  = model.BranchState
)

// 合并规则与总状态。
const (
	MergeAllPass         = merge.AllPass
	MergeAnyPass         = merge.AnyPass
	MergeLastWins        = merge.LastWins
	MergeExplicitPartial = merge.ExplicitPartial

	MergeSucceeded = merge.Succeeded
	MergeFailed    = merge.Failed
	MergePartial   = merge.Partial

	BranchSucceeded = model.BranchSucceeded
	BranchFailed    = model.BranchFailed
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

// MergeBranches 按规则汇总并行分支的分支级结果。
func MergeBranches(rule MergeRule, branches []BranchResult) (MergeOutcome, error) {
	return merge.Merge(rule, branches)
}

// DecisionSet 返回合并规则的判定集合：n 个分支、k 个成功时的总状态。
func DecisionSet(rule MergeRule, n, k int) (MergeStatus, bool, error) {
	return merge.DecisionSet(rule, n, k)
}

// MergeRules 返回全部合并规则，供并排对照。
func MergeRules() []MergeRule { return merge.All() }
