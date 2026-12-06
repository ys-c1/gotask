// Package api 是 gotask 的对外入口。
package api

import (
	"context"
	"time"

	"gotask/internal/cancel"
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
	Stats   = dag.Stats
	Budget  = retry.Budget
	Machine = gate.Machine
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

// Canceller 是一次运行的取消源。Cancel 置位并打断在途等待。
type Canceller = cancel.Controller

// NewCanceller 建取消源，parent 一般为 context.Background()。
func NewCanceller(parent context.Context) *Canceller { return cancel.New(parent) }

// Wait 是可被取消打断的等待，供步骤内的轮询/间隔使用。
func Wait(ctx context.Context, ms int) error {
	return cancel.Wait(ctx, time.Duration(ms)*time.Millisecond)
}

// IsCancelled 判断错误是否由取消导致（含 http 请求被中止）。
func IsCancelled(err error) bool { return cancel.IsCancelled(err) }

// Checkpoint 是执行外通用的取消检查点，例如两个步骤之间做本地计算前。
func Checkpoint(ctx context.Context) error { return cancel.Checkpoint(ctx) }

// BeforeWrite 是写前检查点：先检查取消，再执行写。所有外部写都必须经过它
// （或经 Graph.Write，后者额外计数）。
func BeforeWrite(ctx context.Context, write func() error) error {
	return cancel.BeforeWrite(ctx, write)
}
