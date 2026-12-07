// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/approval"
	"gotask/internal/audit"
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

	// 批量审批（逐条规则 + 逐条约事务 + 逐条独立回滚）。
	ApprovalService  = approval.Service
	ApprovalOptions  = approval.Options
	BatchRequest     = approval.BatchRequest
	BatchResult      = approval.BatchResult
	ApprovalChange   = approval.Change
	ApprovalOperator = approval.Operator
	RuleSet          = approval.RuleSet
	AuditLog         = audit.Log
)

// NewApprovalService 建批量审批服务（零值选项即安全默认：默认规则集/内存存储/哈希链审计）。
func NewApprovalService(o approval.Options) *approval.Service { return approval.New(o) }

// DefaultApprovalRuleSet 返回批量审批必须逐条执行的默认规则集（含 FieldSet 字段集合）。
func DefaultApprovalRuleSet() *approval.RuleSet { return approval.DefaultRuleSet() }

// NewAuditLog 建哈希链审计日志。
func NewAuditLog() *audit.Log { return audit.New() }

// NewScenario200 构造 200 条复核场景（36 条违规=18%，含 5 条高风险）。
func NewScenario200() []approval.Change { return approval.NewScenario200() }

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
