// Package api 是 gotask 的对外入口。
package api

import (
	"time"

	"gotask/internal/backfill"
	"gotask/internal/bizday"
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

	// 业务日切口径与配置中心。
	BizDayConfig = bizday.Config
	BizDayRule   = bizday.Rule
	BizDayCenter = bizday.Center

	// 带业务日标签的补跑任务与按日批次队列。
	BackfillRound = backfill.Round
	BackfillTask  = backfill.Task
	DayBatch      = backfill.Batch
	DayQueue      = backfill.DayQueue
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

// NewBizDayCenter 用配置快照建业务日配置中心。
func NewBizDayCenter(cfg *BizDayConfig) (*BizDayCenter, error) { return bizday.NewCenter(cfg) }

// NewBizDayFileCenter 从配置中心快照文件建业务日配置中心。
func NewBizDayFileCenter(path string) (*BizDayCenter, error) { return bizday.NewFileCenter(path) }

// BizDayOf 按租户口径计算时刻的业务日标签。
func BizDayOf(t time.Time, r BizDayRule) string { return bizday.DayAt(t, r) }

// NewDayQueue 建按业务日分批的补跑队列。
func NewDayQueue(c *BizDayCenter) *DayQueue { return backfill.NewDayQueue(c) }
