// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/readiness"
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

	TaskSpec    = readiness.TaskSpec
	Source      = readiness.Source
	ReadyTable  = readiness.Table
	ReadyPair   = readiness.Pair
	ReadySignal = readiness.Signal
	ReadyLog    = readiness.Log
	ReadyGate   = readiness.Gate
	Alert       = readiness.Alert
	BuildConfig = readiness.BuildConfig
	Round       = readiness.Round
	Comparison  = readiness.Comparison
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

// MustCheck 判定任务是否必须做就绪检查，返回结论与命中的条件。
func MustCheck(t TaskSpec) (string, []string) { return readiness.MustCheck(t) }

// NewReadyTable 建上游就绪表。
func NewReadyTable(pairs ...ReadyPair) *ReadyTable { return readiness.NewTable(pairs...) }

// NewReadyLog 建幂等信号日志。
func NewReadyLog() *ReadyLog { return readiness.NewLog() }

// NewReadyGate 建批次就绪闸门；sink 为 nil 时只记录告警。
func NewReadyGate(batch string, sources []string, openedAt, timeout int, sink readiness.AlertSink) (*ReadyGate, error) {
	return readiness.NewGate(batch, sources, openedAt, timeout, sink)
}

// BuildRounds 构造确定性的调度场景。
func BuildRounds(c BuildConfig) ([]Round, int) { return readiness.BuildRounds(c) }

// CompareVersions 跑「只看时间」与「信号 + 就绪检查」两版并核对差值。
func CompareVersions(rounds []Round, sources []string, every, timeoutTicks int) Comparison {
	return readiness.Compare(rounds, sources, every, timeoutTicks)
}
