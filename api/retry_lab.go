package api

import "gotask/internal/retry"

// 重试时间预算实验的对外类型别名，详见 internal/retry。
type (
	// AccountMode 是预算记账口径。
	AccountMode = retry.AccountMode
	// TimeBudget 是毫秒级时间预算计数器。
	TimeBudget = retry.TimeBudget
	// Clock 是可注入时间源。
	Clock = retry.Clock
	// FakeClock 是确定性虚拟时钟。
	FakeClock = retry.FakeClock
	// CapProvider 按退避序号返回本次上限（队列自适应）。
	CapProvider = retry.CapProvider
	// TaskFunc 是被重试的任务。
	TaskFunc = retry.TaskFunc
	// RunnerConfig 是重试执行器配置。
	RunnerConfig = retry.RunnerConfig
	// Result 是一次重试编排的结果与计量。
	Result = retry.Result
	// Event 是重试轨迹事件。
	Event = retry.Event
	// Outcome 是终态类型。
	Outcome = retry.Outcome
	// Profile 是仿真任务画像。
	Profile = retry.Profile
	// Workload 是可复现群体生成参数。
	Workload = retry.Workload
	// SimConfig 是群体仿真配置。
	SimConfig = retry.SimConfig
	// Stats 是群体汇总计量。
	Stats = retry.Stats
	// CapPoint 是单个 cap 下两口径的配对结果。
	CapPoint = retry.CapPoint
)

const (
	// ModeExecOnly：预算只计执行时间（正确口径）。
	ModeExecOnly = retry.ModeExecOnly
	// ModeWall：预算计墙钟（执行+退避等待，现状有缺陷口径）。
	ModeWall = retry.ModeWall
)

// RetryLabOptions 是“退避×预算”搭配实验的固定参数（与 cmd/retrylab 同口径）。
type RetryLabOptions struct {
	RetryTimes int
	BaseMS     int
	Factor     int
	CapMS      int
	BudgetMS   int64
	IdleCapMS  int
	BusyCapMS  int
	N          int
	Seed       int64
}

// DefaultRetryLabOptions 返回题目事故口径的默认实验参数：
// base=2000ms（第三次退避 8s）、cap=8000ms、墙钟预算 16000ms、
// 自适应区间 [2000(忙), 8000(闲)]、群体 1000、种子 85（白等后失败 24%）。
func DefaultRetryLabOptions() RetryLabOptions {
	wl := retry.DefaultWorkload()
	return RetryLabOptions{
		RetryTimes: 3, BaseMS: 2000, Factor: 2, CapMS: 8000,
		BudgetMS: 16000, IdleCapMS: 8000, BusyCapMS: 2000,
		N: wl.N, Seed: wl.Seed,
	}
}

// DelaysFactor 返回可配倍率的指数退避序列。
func DelaysFactor(times, baseMS, factor, capMS int) []int {
	return retry.DelaysFactor(times, baseMS, factor, capMS)
}

// DelayAt 返回第 attempt 次退避的计划时长。
func DelayAt(attempt, baseMS, factor, capMS int) int {
	return retry.DelayAt(attempt, baseMS, factor, capMS)
}

// NewFakeClock 建虚拟时钟。
func NewFakeClock() *FakeClock { return retry.NewFakeClock() }

// RunRetry 执行“失败→指数退避→重试”循环（支持两种预算口径与自适应 cap）。
func RunRetry(cfg RunnerConfig, task TaskFunc) *Result {
	return retry.Run(cfg, task)
}

// QueueLoad 由队列深度与容量算繁忙度 [0,1]。
func QueueLoad(depth, capacity int) float64 { return retry.QueueLoad(depth, capacity) }

// AdaptiveCap 按队列繁忙度调整退避上限：忙时缩短、闲时放宽。
func AdaptiveCap(idleCapMS, busyCapMS int, load float64) int {
	return retry.AdaptiveCap(idleCapMS, busyCapMS, load)
}

// CapForQueue 是 AdaptiveCap 的队列便捷版。
func CapForQueue(idleCapMS, busyCapMS, depth, capacity int) int {
	return retry.CapForQueue(idleCapMS, busyCapMS, depth, capacity)
}

// QueueCapProvider 构造随繁忙度变化的 CapProvider。
func QueueCapProvider(idleCapMS, busyCapMS int, loadFn func() float64) CapProvider {
	return retry.QueueCapProvider(idleCapMS, busyCapMS, loadFn)
}

// DefaultRetryWorkload 返回标准可复现群体。
func DefaultRetryWorkload() Workload { return retry.DefaultWorkload() }

// Simulate 在确定性虚拟时钟上跑群体仿真。
func Simulate(cfg SimConfig) Stats { return retry.Simulate(cfg) }

// SweepCaps 在同一群体上扫描 cap，每个取值跑两种口径。
func SweepCaps(base SimConfig, profiles []Profile, caps []int) []CapPoint {
	return retry.SweepCaps(base, profiles, caps)
}

// WallBudgetCapUpper 返回墙钟口径下固定预算对应的 cap 安全上界。
func WallBudgetCapUpper(retryTimes, baseMS, factor int, execMS, budgetMS int64) int64 {
	return retry.WallBudgetCapUpper(retryTimes, baseMS, factor, execMS, budgetMS)
}

// WallRequiredBudget 返回墙钟口径完整跑完所需预算。
func WallRequiredBudget(retryTimes, baseMS, factor, capMS int, execMS int64) int64 {
	return retry.WallRequiredBudget(retryTimes, baseMS, factor, capMS, execMS)
}

// ExecRequiredBudget 返回执行口径完整跑完所需预算（只计执行）。
func ExecRequiredBudget(retryTimes int, execMS int64) int64 {
	return retry.ExecRequiredBudget(retryTimes, execMS)
}
