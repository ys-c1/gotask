// Package api 是 gotask 的对外入口。
package api

import (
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

	// 持久化闸门（WAL + 单事务迁移 + 兜底扫描）。
	GateStore   = gate.Store
	GateService = gate.Service
	GateRecord  = gate.GateRecord
	WaitingTask = gate.WaitingTask
	Hold        = gate.Hold
	GateStats   = gate.Stats
)

// 任务终态与闸门状态常量透传。
const (
	TaskWaiting  = gate.TaskWaiting
	TaskReleased = gate.TaskReleased
	TaskRejected = gate.TaskRejected
	TaskExpired  = gate.TaskExpired

	GatePending  = gate.Pending
	GateApproved = gate.Approved
	GateRejected = gate.Rejected
	GateExpired  = gate.Expired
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

// NewGate 建审批闸门（内存态，仅演示用；生产请用 OpenGateStore + NewGateService）。
func NewGate(g Gate) (*Machine, error) { return gate.New(g) }

// OpenGateStore 打开（或新建）WAL 存储并重放重建；进程重启后调用同一接口即可恢复。
func OpenGateStore(path string) (*GateStore, error) { return gate.Open(path) }

// NewGateService 在持久化存储上建闸门协调器。
func NewGateService(st *GateStore) *GateService { return gate.NewService(st) }
