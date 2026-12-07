// Package api 是 gotask 的对外入口。
package api

import (
	"gotask/internal/dag"
	"gotask/internal/gate"
	"gotask/internal/model"
	"gotask/internal/retry"
	"gotask/internal/schedule"
	"gotask/internal/zombie"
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

	// 僵尸判定与自动重派。
	ZombiePolicy    = zombie.Policy
	ZombieTask      = zombie.Task
	ZombieVerdict   = zombie.Verdict
	ZombieRegistry  = zombie.Registry
	ZombieStore     = zombie.Store
	ZombieFileStore = zombie.FileStore
	ZombieJournal   = zombie.Journal
	ZombieReport    = zombie.AuditReport
	ZombieConfusion = zombie.Confusion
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

// 僵尸判定两版模式。
const (
	ZombieModeSingleHeartbeat = zombie.ModeSingleHeartbeat
	ZombieModeDualSignal      = zombie.ModeDualSignal
)

// DefaultZombiePolicy 返回僵尸判定默认阈值（心跳 30s / 进度 90s / 确认 2 轮 / 重派 3 次）。
func DefaultZombiePolicy() ZombiePolicy { return zombie.DefaultPolicy() }

// NewZombieRegistry 建带持久化信号的僵尸扫描队列；journal 可为 nil。
func NewZombieRegistry(store ZombieStore, p ZombiePolicy, mode zombie.Mode, journal *ZombieJournal) (*ZombieRegistry, error) {
	return zombie.NewRegistry(store, p, mode, journal)
}

// NewZombieFileStore 建/打开持久化队列存储（<dir>/tasks.json，重启可回查最后进度时间）。
func NewZombieFileStore(dir string) (*ZombieFileStore, error) { return zombie.NewFileStore(dir) }

// NewZombieJournal 建审计日志（<dir>/events.jsonl）。
func NewZombieJournal(dir string) (*ZombieJournal, error) { return zombie.NewJournal(dir) }

// NewZombieMemStore 建内存队列存储（测试/演示用）。
func NewZombieMemStore() *zombie.MemStore { return zombie.NewMemStore() }

// RunZombieAudit 跑固定 100 条语料（13 个僵尸）的两版误杀/漏判核对，返回报告。
func RunZombieAudit() ZombieReport { return zombie.RunAudit() }
