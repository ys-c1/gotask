package dag

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gotask/internal/model"
)

// StepTimeoutError 表示某一层超过独立超时被终止。
type StepTimeoutError struct {
	Step    string
	Timeout time.Duration
}

func (e *StepTimeoutError) Error() string {
	return fmt.Sprintf("%s: 步骤 %s 超过每层超时 %s", model.ErrLayerTimeout, e.Step, e.Timeout)
}

// Unwrap 支持 errors.Is(err, model.ErrLayerTimeout)。
func (e *StepTimeoutError) Unwrap() error { return model.ErrLayerTimeout }

// RunNames 按拓扑序执行 names 中的步骤（分段提交时 names 即一个段）。
//
//   - 只执行 names 集合内的步骤，其余拓扑节点跳过；
//   - skip 中的步骤视为已完成（检查点续跑），直接跳过；
//   - layerTimeout>0 时，每一层独立计时，超时返回 *StepTimeoutError，
//     已完成步骤记入 run.Done、失败层记入 run.Failed；
//   - ctx 可叠加整链截止时间（调用方 context.WithTimeout），ctx 取消返回其原因。
//
// 注意：model.Step.Fn 不接收 context，无法强杀正在运行的 goroutine；
// 超时后等待方立即返回，Fn 所在 goroutine 会在其自行返回后退出
// （done 通道带 1 缓冲，不会泄漏发送阻塞）。生产 Fn 应保证自身有界、
// 可重试且副作用幂等，配合段级检查点续跑。
func (g *Graph) RunNames(ctx context.Context, names []string, layerTimeout time.Duration, skip map[string]bool) (*model.Run, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	order, err := g.Topo()
	if err != nil {
		return nil, err
	}
	wanted := make(map[string]bool, len(names))
	for _, n := range names {
		if _, ok := g.steps[n]; !ok {
			return nil, fmt.Errorf("%w: 步骤不存在 %s", model.ErrBadOption, n)
		}
		wanted[n] = true
	}
	run := &model.Run{ID: "run"}
	for _, name := range order {
		if !wanted[name] {
			continue
		}
		if skip != nil && skip[name] {
			continue
		}
		if err := runStep(ctx, name, g.steps[name].Fn, layerTimeout); err != nil {
			run.Failed = name
			return run, err
		}
		run.Done = append(run.Done, name)
	}
	return run, nil
}

// runStep 执行单个 Fn 并施加层超时/上下文取消。
func runStep(ctx context.Context, name string, fn func() error, layerTimeout time.Duration) error {
	stepCtx := ctx
	var cancel context.CancelFunc
	if layerTimeout > 0 {
		stepCtx, cancel = context.WithTimeout(ctx, layerTimeout)
		defer cancel()
	}
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-stepCtx.Done():
		// 父 ctx（整链截止/主动取消）优先上报其原因。
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(stepCtx.Err(), context.DeadlineExceeded) {
			return &StepTimeoutError{Step: name, Timeout: layerTimeout}
		}
		return stepCtx.Err()
	}
}
