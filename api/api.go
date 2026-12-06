// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/retention"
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

	// 保留策略与复盘核对。
	RetentionPolicy    = retention.Policy
	RetentionStatus    = retention.Status
	RetentionField     = retention.Field
	RetentionPairCheck = retention.PairCheck
	RetentionReport    = retention.AuditReport
	RetentionVersion   = retention.Version
	RetentionRequest   = retention.ReviewRequest
	RetentionVerdict   = retention.Verdict
	ResultRecord       = retention.ResultRecord
	ResultTable        = retention.ResultTable
	LogStore           = retention.LogStore
	ColdStore          = retention.ColdStore
	ColdIndex          = retention.ColdIndex
	Archiver           = retention.Archiver
	Cleaner            = retention.Cleaner
	CleanReport        = retention.CleanReport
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

// AlignedRetentionPolicy 返回成对对齐后的保留策略（结果/日志 30 天、
// 失败加长 30 天、冷对象/索引 90 天）。
func AlignedRetentionPolicy() RetentionPolicy { return retention.AlignedPolicy() }

// LegacyRetentionPolicy 复现事故旧策略（结果 7 天/日志 30 天错位、冷索引缺失）。
func LegacyRetentionPolicy() RetentionPolicy { return retention.LegacyPolicy() }

// RetentionFields 返回必须对齐的保留字段集合（两版取值并排）。
func RetentionFields() []RetentionField { return retention.AlignedFields() }

// RunRetentionAudit 跑固定种子的两版保留策略复盘可用率核对。
func RunRetentionAudit() *RetentionReport {
	return retention.RunAudit(retention.DefaultAuditConfig())
}

// NewRetentionResult 构造带校验和的结果记录。
func NewRetentionResult(batchID, runID, task string, status RetentionStatus, finishedAt int, payload []byte) *ResultRecord {
	return retention.NewResult(batchID, runID, task, status, finishedAt, payload)
}

// NewRetentionTable / NewRetentionLogStore / NewColdStore / NewColdIndex 建存储。
func NewRetentionTable() *ResultTable { return retention.NewResultTable() }
func NewRetentionLogStore() *LogStore { return retention.NewLogStore() }
func NewColdObjectStore() *ColdStore  { return retention.NewColdStore() }
func NewColdBatchIndex() *ColdIndex   { return retention.NewColdIndex() }
func NewRetentionArchiver(cold *ColdStore, index *ColdIndex) *Archiver {
	return retention.NewArchiver(cold, index)
}
func NewRetentionCleaner(p RetentionPolicy, results *ResultTable, logs *LogStore, cold *ColdStore, index *ColdIndex) *Cleaner {
	return retention.NewCleaner(p, results, logs, cold, index)
}
