// Package api 是 gotask 的对外入口。
package api

import (
	"time"

	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/rate"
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

	RateBounds  = rate.Bounds
	RatePlan    = rate.Plan
	RateLoad    = rate.Load
	RateBudget  = rate.Budget
	RateControl = rate.Controller
)

// Options 是所有可调参数的唯一入口。
type Options struct {
	RetryTimes int
	BaseMS     int
	CapMS      int
	Budget     int
	Backfill   BackfillOptions
}

// BackfillOptions 是回填限速参数。速率不是写死的值：
// 下限由窗口反推，上限由连接预算和扫描器饱和共同截断，运行值再随负载余量浮动。
type BackfillOptions struct {
	Batch     int     // 每批行数
	BatchSec  float64 // 单批占用连接秒数
	Pool      int     // 连接池上限
	Spare     int     // 留给突发流量、不借给回填的连接
	WindowSec int     // 回填窗口
	Slack     float64 // 窗口收尾余量比例，如 0.2 表示最慢只用到 80% 窗口
	Soft      float64 // 分片权重指数，大分片降速、小分片加速
	ScanMax   float64 // 扫描器饱和上限，批/秒
}

// DefaultBackfillOptions 返回默认参数。
func DefaultBackfillOptions() BackfillOptions {
	return BackfillOptions{Batch: 10000, BatchSec: 4, Pool: 40, Spare: 3, WindowSec: 6000, Slack: 0.2, Soft: 0.25, ScanMax: 4}
}

// DefaultOptions 返回默认参数。
func DefaultOptions() Options {
	return Options{RetryTimes: 3, BaseMS: 200, CapMS: 5000, Budget: 10, Backfill: DefaultBackfillOptions()}
}

// BackfillBounds 按分片行数与线上当前连接数给出当轮速度区间。
// 下限保证窗口扫完；上限取“扫描器饱和”与“连接预算”的较小值。
// 同一个区间在高峰会被预算压到接近下限、在低谷放开到上限，
// 因而既不会在低峰白等，也不会在高峰挤掉线上查询。
func BackfillBounds(o BackfillOptions, rows []int, online int) (RateBounds, error) {
	lo, err := rate.MinTotalRate(rows, o.Batch, o.WindowSec, o.Slack, o.Soft)
	if err != nil {
		return RateBounds{}, err
	}
	bud := RateBudget{Pool: o.Pool, Online: online, Spare: o.Spare, BatchSec: o.BatchSec}
	top, err := bud.MaxRate()
	if err != nil {
		return RateBounds{}, err
	}
	if top > o.ScanMax {
		top = o.ScanMax
	}
	if top < lo {
		// 高峰预算不足以下限：区间退化为下限，实际运行值仍按预算，
		// 由 Decide 的 Plan.Short 标记窗口风险。
		top = lo
	}
	return RateBounds{Min: lo, Max: top}, nil
}

// BackfillPlan 给出当轮速率、并发连接数与剩余连接预算。
func BackfillPlan(o BackfillOptions, l RateLoad, rows []int, online int) (RatePlan, error) {
	b, err := BackfillBounds(o, rows, online)
	if err != nil {
		return RatePlan{}, err
	}
	bud := RateBudget{Pool: o.Pool, Online: online, Spare: o.Spare, BatchSec: o.BatchSec}
	return rate.Decide(b, l, o.Batch, bud)
}

// BackfillShardRates 把总速率按分片行数切分。
func BackfillShardRates(o BackfillOptions, total float64, rows []int) ([]float64, error) {
	return rate.ShardRates(total, rows, o.Soft)
}

// BackfillFinish 返回最慢分片的完成时间；total 为总速率（批/秒）。
func BackfillFinish(o BackfillOptions, total float64, rows []int) (time.Duration, error) {
	return rate.Slowest(rows, o.Batch, total, o.Soft)
}

// OnlineTimeoutRate 估算回填占用 backfillConns 时线上查询的超时占比。
func OnlineTimeoutRate(pool, backfillConns int, onlineLoad float64) float64 {
	return rate.TimeoutRate(pool, backfillConns, onlineLoad)
}

// CalibrateOnlineLoad 由实测超时占比反推线上连接当量。
func CalibrateOnlineLoad(pool, backfillConns int, observed float64) (float64, error) {
	return rate.CalibrateLoad(pool, backfillConns, observed)
}

// BackfillWindowFloor 返回窗口允许的最慢总速率；用于核对下限是否真的来得及。
func BackfillWindowFloor(o BackfillOptions, rows []int) (float64, error) {
	return rate.MinTotalRate(rows, o.Batch, o.WindowSec, o.Slack, o.Soft)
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
