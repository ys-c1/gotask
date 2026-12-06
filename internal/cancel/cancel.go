// Package cancel 把取消信号、写前检查点与可中断等待收在一处。
//
// 取消分两层：
//   - 信号层：Controller 置位并关闭 ctx.Done()，用于打断正在等待的调用；
//   - 检查点层：执行器在每个步骤前检查，步骤在每次落笔前检查。
//
// 检查点必须放在写之前。放在写之后只能拦住后续步骤，拦不住紧挨着的那次写，
// 对这次写来说等于没有检查点。
package cancel

import (
	"context"
	"errors"
	"time"

	"gotask/internal/model"
)

// Controller 是一次运行的取消源。
type Controller struct {
	ctx  context.Context
	stop context.CancelCauseFunc
}

// New 建一个可从外部取消的上下文。取消原因固定为 model.ErrCancelled，
// 父上下文自身的取消/超时会原样向上传播。
func New(parent context.Context) *Controller {
	ctx, stop := context.WithCancelCause(parent)
	return &Controller{ctx: ctx, stop: stop}
}

// Context 返回供执行器与步骤使用的上下文。
func (c *Controller) Context() context.Context { return c.ctx }

// Cancel 置位取消并关闭 Done 通道；已在等待的 ctx 使用者会立即被唤醒。
func (c *Controller) Cancel() { c.stop(model.ErrCancelled) }

// Cancelled 报告信号是否已置位。
func (c *Controller) Cancelled() bool { return c.ctx.Err() != nil }

// Cause 返回取消原因；未取消时返回 nil。
func (c *Controller) Cause() error { return context.Cause(c.ctx) }

// Cancelled 报告 ctx 上的取消信号是否已置位。
func Cancelled(ctx context.Context) bool { return ctx != nil && ctx.Err() != nil }

// Checkpoint 是所有执行路径上的取消检查点。未取消返回 nil；
// 已取消返回取消原因（本包取消为 model.ErrCancelled）。
func Checkpoint(ctx context.Context) error {
	if ctx == nil {
		return model.ErrBadOption
	}
	if ctx.Err() == nil {
		return nil
	}
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return model.ErrCancelled
}

// BeforeWrite 是写前检查点：先检查取消，再执行写。
// 检查与写在同一个调用里，保证不存在“先写后查”的路径。
//
// 写本身一旦开始就无法被撤销（取消不会回滚在途写），这里保证的是
// 取消被观察到之后不再开始新的写。
func BeforeWrite(ctx context.Context, write func() error) error {
	if err := Checkpoint(ctx); err != nil {
		return err
	}
	return write()
}

// Wait 是可被取消打断的等待。取消时立即返回取消原因，而不是等满 d。
// 网络调用不必用它：把 ctx 交给 http.NewRequestWithContext 即可。
func Wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return Checkpoint(ctx)
	case <-t.C:
		return nil
	}
}

// IsCancelled 判断错误是否由取消/超时导致。net/http 的错误经 Unwrap
// 后也能命中 context.Canceled。
func IsCancelled(err error) bool {
	return err != nil && (errors.Is(err, model.ErrCancelled) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded))
}
