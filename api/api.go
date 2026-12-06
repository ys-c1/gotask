// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/heartbeat"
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

	// 心跳租约与核对仿真。
	HeartbeatConfig   = heartbeat.Config
	HeartbeatBeat     = heartbeat.Beat
	HeartbeatConn     = heartbeat.ConnState
	HeartbeatTracker  = heartbeat.Tracker
	HeartbeatEvent    = heartbeat.Event
	HeartbeatCounters = heartbeat.Counters
	HeartbeatPoint    = heartbeat.Point
	HeartbeatTotals   = heartbeat.Totals
	HeartbeatEpisode  = heartbeat.Episode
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

// DefaultHeartbeatConfig 返回心跳核对的 Canonical 配置
// （Smax=10、SLA=45、租约 2h、续期宽限 1h、推荐 h=12）。
func DefaultHeartbeatConfig() HeartbeatConfig { return heartbeat.DefaultConfig() }

// HeartbeatBounds 推导心跳间隔 h 的可行整数区间 [Min, Max]：
// 下界 Smax+1（h 必须严格大于最长单步），上界 floor(SLA/(租约倍数+宽限倍数))。
func HeartbeatBounds(c HeartbeatConfig) (min, max int, err error) { return c.Bounds() }

// NewHeartbeatTracker 建调度侧心跳租约管理器。
func NewHeartbeatTracker(c HeartbeatConfig) (*HeartbeatTracker, error) {
	return heartbeat.NewTracker(c)
}

// HeartbeatCorpus 返回确定性核对语料（20 长任务 + 12 抖动 + 8 崩溃 + 8 分区）。
func HeartbeatCorpus() []HeartbeatEpisode { return heartbeat.CanonicalCorpus() }

// HeartbeatSweep 用 Canonical 配置与语料扫描 h=1..24，返回两种策略的计数。
func HeartbeatSweep() []HeartbeatPoint { return heartbeat.DefaultSweep() }
