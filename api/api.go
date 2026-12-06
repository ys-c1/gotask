// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/retry"
	"gotask/internal/schedule"
	"gotask/internal/state"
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
	Kind    = state.Kind
	Key     = state.Key
	Slot    = state.Slot
	Store   = state.Store
	Writer  = state.Writer
)

// 必须外置的状态类别。
const (
	KindDAGDone = state.KindDAGDone
	KindStepOut = state.KindStepOut
	KindRunFail = state.KindRunFail
	KindBudget  = state.KindBudget
	KindGate    = state.KindGate
	KindDedup   = state.KindDedup
	KindQuota   = state.KindQuota
	KindPlan    = state.KindPlan
	RunStepID   = state.RunStepID
)

// 外置状态的错误分类。
var (
	ErrStateNotFound = state.ErrNotFound
	ErrStateCorrupt  = state.ErrCorrupt
	ErrStateBadKey   = state.ErrBadKey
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

// NewMemStore 建进程内状态存储（测试/单机用）。
func NewMemStore() *state.MemStore { return state.NewMemStore() }

// NewWriter 建某类状态的外置写入器。
func NewWriter(s Store, k Kind) (*Writer, error) { return state.NewWriter(s, k) }

// PutState 装箱并写外置状态。
func PutState(w *Writer, taskID, stepID string, payload []byte) error {
	return w.Put(Key{TaskID: taskID, StepID: stepID}, payload)
}

// GetState 读回并校验外置状态。
func GetState(s Store, taskID, stepID string, k Kind) ([]byte, error) {
	return state.Get(s, Key{TaskID: taskID, StepID: stepID}, k)
}

// ReplayState 换执行者后按任务号+步骤号回查进度。
func ReplayState(s Store, taskID string, steps []string, k Kind) (map[string]bool, []string, error) {
	return state.Replay(s, taskID, steps, k)
}

// RequiredState 返回必须外置的状态类别集合。
func RequiredState() []Kind { return state.Required() }
