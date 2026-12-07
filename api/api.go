// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/approval"
	"gotask/internal/dag"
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

	// 审批链：轮次、历史留存、撤回与重提。
	Chain          = approval.Chain
	ChainExport    = approval.Export
	RoundView      = approval.RoundView
	ApprovalRecord = approval.Record
	Notification   = approval.Notification
	Notifier       = approval.Notifier
	MemoryNotifier = approval.MemoryNotifier
	RetentionRule  = approval.RetentionRule
	GapReport      = approval.GapReport
)

// 审批链状态与记录类型常量透传。
const (
	ChainEmpty     = approval.StateEmpty
	ChainPending   = approval.StatePending
	ChainApproved  = approval.StateApproved
	ChainRejected  = approval.StateRejected
	ChainWithdrawn = approval.StateWithdrawn
)

// 审批链领域错误透传。
var (
	ErrUseResubmit          = approval.ErrUseResubmit
	ErrRoundReadOnly        = approval.ErrRoundReadOnly
	ErrTransactionWithdrawn = approval.ErrTransactionWithdrawn
	ErrNotifierMissing      = approval.ErrNotifierMissing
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

// NewChain 建一条审批链。默认保留撤回历史；WithClearHistoryOnWithdraw 仅供
// 核对两版缺口时复现缺陷行为，生产路径不要开启。
func NewChain(id string, opts ...approval.Option) (*Chain, error) {
	return approval.NewChain(id, opts...)
}

// WithNotifier 指定撤回通知器；默认使用内存通知器。
func WithNotifier(n Notifier) approval.Option { return approval.WithNotifier(n) }

// WithClearHistoryOnWithdraw 开启/关闭“撤回清空历史”的缺陷策略。
func WithClearHistoryOnWithdraw(on bool) approval.Option {
	return approval.WithClearHistoryOnWithdraw(on)
}

// RetentionRules 返回撤回时必须保留的记录集合。
func RetentionRules() []RetentionRule { return approval.RetentionRules() }

// CheckWithdrawGap 跑保留版与清空版的并排核对。
func CheckWithdrawGap() (GapReport, error) { return approval.RunWithdrawGapCheck() }
