// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/dag"
	"gotask/internal/dlq"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/reconcile"
	"gotask/internal/retry"
	"gotask/internal/saga"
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

	// 补偿报告与死信。
	CompReport  = dag.Report
	StepOutcome = dag.StepOutcome
	DLQEntry    = dag.DLQEntry
	DeadLetter  = dlq.Entry
	DeadLetterQ = dlq.Queue

	// 对账。
	Ledger       = reconcile.Ledger
	EffectRecord = reconcile.EffectRecord
	Finding      = reconcile.Finding

	// 复盘模拟。
	Scenario    = saga.Scenario
	SagaMetrics = saga.Metrics
)

// 回查状态与对账发现、补偿动作常量透传。
const (
	EffectAbsent  = model.EffectAbsent
	EffectPresent = model.EffectPresent
	EffectUnknown = model.EffectUnknown

	FindingHalfDone  = reconcile.FindingHalfDone
	FindingAmbiguous = reconcile.FindingAmbiguous
	FindingDLQOpen   = reconcile.FindingDLQOpen

	DLQStatusOpen     = dlq.StatusOpen
	DLQStatusResolved = dlq.StatusResolved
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

// CompensateRun 对一次执行做完整补偿：失败步先回查再补偿，无法认领进死信。
func CompensateRun(g *Graph, run *Run) *CompReport { return g.CompensateRun(run) }

// CompensationSet 返回必须补偿的步骤集合（已完成步 + 失败步自身）。
func CompensationSet(g *Graph, run *Run) []string { return g.CompensationSet(run) }

// ProbeSet 返回必须注册回查的步骤集合（所有带外部副作用的步骤）。
func ProbeSet(g *Graph) []string { return g.ProbeSet() }

// NewDLQ 建死信队列。
func NewDLQ() *DeadLetterQ { return dlq.New() }

// EnqueueDLQ 把补偿报告里的死信入队。
func EnqueueDLQ(q *DeadLetterQ, rep *CompReport) []DeadLetter {
	return q.Enqueue(rep.DLQ)
}

// Reconcile 对账：比对账面与外部副作用，输出半完成/无法判定发现。
func Reconcile(runID string, ledger Ledger) []Finding {
	return reconcile.Reconcile(runID, ledger)
}

// ReconcileWithDLQ 合并死信队列待处理条目后的对账发现。
func ReconcileWithDLQ(findings []Finding, q *DeadLetterQ) []Finding {
	return reconcile.WithDLQ(findings, q)
}

// PostmortemScenarios 返回复盘模拟的固定 1000 场景。
func PostmortemScenarios() []Scenario { return saga.Scenarios() }

// SimulateLegacy 跑无回查的旧补偿策略。
func SimulateLegacy(scenarios []Scenario) (SagaMetrics, []Finding) {
	return saga.SimulateLegacy(scenarios)
}

// SimulateFixed 跑带回查、死信、对账的新补偿策略。
func SimulateFixed(scenarios []Scenario) (SagaMetrics, *DeadLetterQ, []Finding) {
	return saga.SimulateFixed(scenarios)
}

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
