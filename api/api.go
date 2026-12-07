// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/approval"
	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/retry"
	"gotask/internal/schedule"
	"gotask/internal/sod"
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

	// 职责分离与审批。
	SoDConfig = sod.Config
	SoDPair   = sod.Pair
	SoDRole   = sod.Role
	SoDActor  = sod.Actor
	SoDDuty   = sod.Duty
	SoDResult = sod.Decision

	ApprovalRequest  = approval.Request
	ApprovalRecord   = approval.Record
	ApprovalDecision = approval.DecisionRecord
	ApprovalAudit    = approval.AuditEntry
	ApprovalStore    = approval.Store
	ApprovalService  = approval.Service
)

// 审批状态与审计动作常量透传。
const (
	ApprovalPending   = approval.StatusPending
	ApprovalApproved  = approval.StatusApproved
	ApprovalRejected  = approval.StatusRejected
	ApprovalWithdrawn = approval.StatusWithdrawn
	ApprovalExecuted  = approval.StatusExecuted

	AuditSubmit   = approval.ActionSubmit
	AuditApprove  = approval.ActionApprove
	AuditReject   = approval.ActionReject
	AuditWithdraw = approval.ActionWithdraw
	AuditOverturn = approval.ActionOverturn
	AuditDeny     = approval.ActionDeny
	AuditConfig   = approval.ActionConfig
	AuditExempted = approval.ActionExempted
	AuditExecute  = approval.ActionExecute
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

// ---- 审批与职责分离 ----

// DefaultSoDConfig 返回严格版角色分离规则（管理员兼任关闭）。
func DefaultSoDConfig() SoDConfig { return sod.DefaultConfig() }

// SmallTeamSoDConfig 返回小团队规则：允许管理员在额度内兼任，必须留依据。
func SmallTeamSoDConfig() SoDConfig { return sod.SmallTeamConfig() }

// ParseSoDConfig 从配置中心下发的 JSON 解析并校验规则。
func ParseSoDConfig(data []byte) (SoDConfig, error) { return sod.ParseConfig(data) }

// EvalSoD 单独执行一次职责分离校验，供调用方在提交前自检。
func EvalSoD(c SoDConfig, d SoDDuty) SoDResult { return sod.Evaluate(c, d) }

// OpenApprovalStore 打开（或新建）审批存储并重放 WAL。
func OpenApprovalStore(path string) (*ApprovalStore, error) { return approval.Open(path) }

// NewApprovalService 在审批存储上建服务。
func NewApprovalService(st *ApprovalStore) *ApprovalService { return approval.NewService(st) }
