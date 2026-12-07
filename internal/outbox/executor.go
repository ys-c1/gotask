// Package outbox 的本文件提供步骤执行器：步骤函数在确定成功前不产生
// 任何外部副作用，成功后才把返回的 Effect 整段落盘。
package outbox

import (
	"errors"
	"fmt"
	"time"

	"gotask/internal/retry"
)

// DeferredFn 是带延后副作用的步骤函数：只做本地计算，不直接打外部系统。
// 返回 nil 表示步骤确定成功，effects 随后整段落盘；
// 返回可重试错误时执行器重试本步骤，上一轮的 effects 直接作废、从未落盘。
type DeferredFn func() (effects []Effect, err error)

// Executor 把步骤重试与副作用提交拆成两阶段。
type Executor struct {
	box       *Outbox
	rules     Rule
	delays    []int
	recoverer retry.Recoverable
	wait      func(ms int)
}

// NewExecutor 建执行器。delays 是步骤级退避表（区别于 Flush 的投递退避）。
func NewExecutor(box *Outbox, rules Rule, delays []int, recoverer retry.Recoverable) (*Executor, error) {
	if box == nil {
		return nil, errors.New("outbox 为空")
	}
	if recoverer == nil {
		return nil, errors.New("可重试判定为空")
	}
	return &Executor{
		box:       box,
		rules:     rules,
		delays:    delays,
		recoverer: recoverer,
		wait:      func(ms int) { time.Sleep(time.Duration(ms) * time.Millisecond) },
	}, nil
}

// SetWait 替换等待实现，测试用。
func (x *Executor) SetWait(w func(ms int)) {
	if w != nil {
		x.wait = w
	}
}

// Execute 跑一个步骤：重试到确定成功后才把副作用整段落盘。
//
// 保证：
//   - 外部步骤的 Effect 只在 fn 最后一次成功后入箱，重试期间外部无感知；
//   - 本地步骤（Rule.Local 登记）不允许返回副作用，防止误延后或误外发；
//   - 步骤级预算耗尽返回 retry.ErrBudgeted，副作用一条都不会落盘。
func (x *Executor) Execute(step string, budget *retry.Budget, fn DeferredFn) (attempts int, err error) {
	if fn == nil {
		return 0, errors.New("步骤函数为空")
	}
	local := !x.rules.IsExternal(step)
	for {
		effects, runErr := fn()
		attempts++
		if runErr == nil {
			if local && len(effects) > 0 {
				return attempts, fmt.Errorf("本地步骤 %s 不得产生外部副作用", step)
			}
			if len(effects) > 0 {
				if _, enqErr := x.box.Enqueue(step, effects...); enqErr != nil {
					return attempts, fmt.Errorf("步骤 %s 副作用落盘失败: %w", step, enqErr)
				}
			}
			return attempts, nil
		}
		lastErr := runErr
		if !retry.ShouldRetry(runErr, x.recoverer, budget) {
			return attempts, lastErr
		}
		if !budget.Take() {
			return attempts, retry.ErrBudgeted
		}
		idx := attempts - 1
		if idx >= len(x.delays) {
			idx = len(x.delays) - 1
		}
		if idx >= 0 && x.delays[idx] > 0 {
			x.wait(x.delays[idx])
		}
	}
}
