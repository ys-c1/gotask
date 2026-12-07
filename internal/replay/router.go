package replay

import (
	"fmt"

	"gotask/internal/model"
)

// Route 是队列对一次重放的分流决定。
type Route int

const (
	RouteReplay  Route = iota // 带幂等键重新执行，重复写在台账侧折叠
	RouteSkip                 // 检查点显示已完成，直接跳过不重放
	RouteDeadLetter           // 不可重入且状态不明，转人工死信，禁止盲放
)

// StepState 是一次任务失败后，某步骤在检查点里的状态。
type StepState int

const (
	StateSucceeded StepState = iota // 上次执行已成功，结果已落库
	StateAttempted                  // 执行过但成败不明（超时/进程崩溃）
	StateNotStarted                 // 上次执行没走到
)

// Route 决定步骤 s 在状态 st 下的重放走向。
//
// 可重入步骤：已成功也允许带键重放（由幂等键折叠重复写）；无键且类别要求
// 证明时转死信，防止资金类裸放。
// 不可重入步骤：已成功一律跳过；状态不明一律死信；只有没启动过才允许执行。
func (p *Planner) Route(s model.Step, st StepState, idemKey string) (Route, error) {
	r := p.Effective(s)
	if r == model.ReentrantUnknown {
		return RouteDeadLetter, fmt.Errorf("%w: 步骤 %s", model.ErrUndeclared, s.Name)
	}
	pol, ok := p.policies[s.Class]
	if !ok {
		return RouteDeadLetter, fmt.Errorf("%w: 步骤 %s 类别 %s 无重放策略", model.ErrBadOption, s.Name, s.Class)
	}
	if r == model.Reentrant {
		if pol.RequireProof && idemKey == "" {
			return RouteDeadLetter, nil // 资金/扫表类重放必须带键
		}
		return RouteReplay, nil
	}
	// NonReentrant：已写过的绝不能再写一遍
	switch st {
	case StateSucceeded:
		return RouteSkip, nil
	case StateAttempted:
		return RouteDeadLetter, nil
	default:
		return RouteReplay, nil
	}
}
