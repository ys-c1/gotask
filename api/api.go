// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/approval"
	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/retry"
	"gotask/internal/schedule"
	"gotask/internal/sim"
)

// 类型别名。
type (
	Step         = model.Step
	Run          = model.Run
	Plan         = model.Plan
	Gate         = model.Gate
	Change       = model.Change
	Graph        = dag.Graph
	Budget       = retry.Budget
	Machine      = gate.Machine
	Policy       = approval.Policy
	PolicyConfig = approval.PolicyConfig
	TierConfig   = approval.TierConfig
	Tier         = approval.Tier
	Registry     = approval.Registry
	SimConfig    = sim.Config
	SimResult    = sim.Result
	SimTierStat  = sim.TierStat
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

// 审批超时默认动作常量。
const (
	AutoApprove = approval.AutoApprove
	AutoReject  = approval.AutoReject
	Escalate    = approval.Escalate
	Unbounded   = approval.Unbounded
)

// NewRegistry 建分档策略注册表，subflowNames 自动挂收紧的子流程策略。
func NewRegistry(subflowNames ...string) *Registry {
	return approval.DefaultRegistry(subflowNames...)
}

// LoadPolicy 按配置原子替换主流程与子流程策略，监管口径调整即时生效。
func LoadPolicy(r *Registry, main PolicyConfig, subs map[string]PolicyConfig) error {
	return r.Load(main, subs)
}

// LoadPolicyJSON 从 JSON 字节原子替换策略。
func LoadPolicyJSON(r *Registry, raw []byte) error { return r.LoadJSON(raw) }

// RunSim 跑一次确定性代价核对模拟。
func RunSim(c SimConfig) (SimResult, error) { return sim.Run(c) }

// MainCalib / SubflowCalib 返回标定参数。
func MainCalib() map[string]sim.Calib    { return sim.MainCalib() }
func SubflowCalib() map[string]sim.Calib { return sim.SubflowCalib() }

// DefaultMainPolicy 返回编译后的主流程默认策略。
func DefaultMainPolicy() Policy { return approval.DefaultMainPolicy() }

// DefaultSubflowConfig 返回子流程默认配置。
func DefaultSubflowConfig() PolicyConfig { return approval.DefaultSubflowConfig() }
