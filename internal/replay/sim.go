package replay

import (
	"fmt"

	"gotask/internal/model"
)

// SimConfig 是一次重试事故的复现参数。
type SimConfig struct {
	Tasks      int          // 批次内任务总数
	FailTask   int          // 第几个任务失败（0 基下标）
	Retries    int          // 失败后重试次数（题述为 3）
	WriteSteps []model.Step // 批次内的写步骤（按拓扑序）
	FailAfter  int          // 失败任务已成功落库的前缀步数；其后一个步骤视为 attempted
}

// SimResult 是两版（无标记 / 有标记）重放的对账结果。
type SimResult struct {
	Baseline   *Ledger // 无标记：队列一视同仁，整条触达前缀盲放
	Marked     *Ledger // 有标记：按可重入标记分流
	DeadLetter int     // 有标记版本转死信的条数（需人工核对，未盲目重放）
	Skipped    int     // 有标记版本因不可重入而跳过的条数
}

// key 生成一条写入记录的稳定幂等键：只取决于业务身份（任务+步骤），与尝试次数无关。
func key(task int, step string) string {
	return fmt.Sprintf("t%d/%s", task, step)
}

// Simulate 复现并重放。同一批步骤同时跑两本台账，保证两版输入完全一致、可对比。
func (p *Planner) Simulate(c SimConfig) (*SimResult, error) {
	if c.Tasks <= 0 || c.FailTask < 0 || c.FailTask >= c.Tasks || c.Retries < 0 {
		return nil, fmt.Errorf("%w: 模拟参数非法", model.ErrBadOption)
	}
	if c.FailAfter < 0 || c.FailAfter >= len(c.WriteSteps) {
		return nil, fmt.Errorf("%w: 失败点超出步骤范围", model.ErrBadOption)
	}
	if err := p.AssertDeclared(c.WriteSteps); err != nil {
		return nil, err
	}
	base := NewLedger()
	marked := NewLedger()
	dead, skipped := 0, 0

	for t := 0; t < c.Tasks; t++ {
		if t != c.FailTask {
			// 成功任务：两版都只写一遍，结果一致。
			for _, s := range c.WriteSteps {
				k := key(t, s.Name)
				base.BlindWrite(k)
				marked.KeyedWrite(k)
			}
			continue
		}

		// 失败任务：前缀 FailAfter 步已成功；紧接着一步执行过但状态不明。
		touched := c.FailAfter + 1
		states := make([]StepState, touched)
		for i := range states {
			if i < c.FailAfter {
				states[i] = StateSucceeded
			} else {
				states[i] = StateAttempted
			}
		}
		// 首次执行：触达的步骤都写了一遍（attempted 那步是否真落库未知，台账按已写保守计）。
		for i := 0; i < touched; i++ {
			k := key(t, c.WriteSteps[i].Name)
			base.BlindWrite(k)
			marked.KeyedWrite(k)
		}

		// 之后重试 Retries 次。无标记版本不区分步骤，整条触达前缀每次整体重放；
		// 有标记版本逐步骤按 Route 分流。
		for attempt := 1; attempt <= c.Retries; attempt++ {
			for i, s := range c.WriteSteps[:touched] {
				k := key(t, s.Name)
				base.BlindWrite(k) // 无标记：无脑再写一遍

				r, err := p.Route(s, states[i], k)
				if err != nil {
					return nil, err
				}
				switch r {
				case RouteReplay:
					// 可重入且带键：真正再执行一次，但重复写被幂等键折叠
					marked.KeyedWrite(k)
				case RouteSkip:
					skipped++ // 不可重入且已成功：跳过，不产生写入
				case RouteDeadLetter:
					dead++ // 不可重入且状态不明：转人工，禁止盲放
				}
			}
		}
	}

	return &SimResult{Baseline: base, Marked: marked, DeadLetter: dead, Skipped: skipped}, nil
}
