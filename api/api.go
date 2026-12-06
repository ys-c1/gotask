// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/retry"
	"gotask/internal/schedule"
	"gotask/internal/wait"
)

// 类型别名。
type (
	Step      = model.Step
	Run       = model.Run
	Plan      = model.Plan
	Gate      = model.Gate
	Graph     = dag.Graph
	Budget    = retry.Budget
	Machine   = gate.Machine
	Wait      = wait.Record
	Waits     = wait.Manager
	WaitStore = wait.Store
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

// OpenWaits 从存储恢复等待标记。
// 等待标记必须落存储；重启后凭 CallbackID 继续匹配回调。
func OpenWaits(s WaitStore) (*Waits, error) { return wait.Open(s) }

// NewFileWaitStore 建文件存储，Put 返回时已落盘。
func NewFileWaitStore(path string) *wait.FileStore { return wait.NewFileStore(path) }

// NewMemWaitStore 建内存存储，仅供测试。
func NewMemWaitStore() *wait.MemStore { return wait.NewMemStore() }
