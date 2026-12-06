package orch

import (
	"errors"

	"gotask/internal/dag"
)

// Strategy 是失败恢复策略。
type Strategy int

const (
	// Full 是现状：补偿全部已成功步骤，重试从第一步开始。
	Full Strategy = iota
	// RetryOnly 只重试失败步，不补偿、不重跑已成功步骤。
	RetryOnly
	// CompensateThenRetry 先逆序补偿“已成功且不可重入”的步骤，再重试失败步
	// 以及被补偿过、因而必须重跑的步骤。
	CompensateThenRetry
)

func (s Strategy) String() string {
	switch s {
	case Full:
		return "全量补偿+从头重试"
	case RetryOnly:
		return "只重试失败步"
	case CompensateThenRetry:
		return "先补偿后重试"
	}
	return "未知"
}

// Result 是一次失败恢复的执行账。
type Result struct {
	Compensated []string // 被补偿的步骤，逆拓扑序
	Retried     []string // 被重跑的成功步骤（含因补偿而必须重跑的）
	FirstPass   []string // 首轮已成功的步骤
	Failed      string   // 失败步，各策略都要重试它一次
	OrderOK     bool     // 是否先补偿后重试
}

// Repeated 是重复执行的次数：补偿回退 + 成功步骤的重跑。
func (r Result) Repeated() int { return len(r.Compensated) + len(r.Retried) }

// RepeatShare 是重复执行占比：重复执行次数 / 首轮成功步数。
// 即每完成一步首轮成功的工作量，额外付出多少重复执行。
// 首轮全部成功的链路上，全量策略为 2k/k = 2，精确策略为 2c/k。
func (r Result) RepeatShare() float64 {
	if len(r.FirstPass) == 0 {
		return 0
	}
	return float64(r.Repeated()) / float64(len(r.FirstPass))
}

// ErrReversedOrder 表示补偿与重试的顺序被颠倒。
var ErrReversedOrder = errors.New("必须先补偿再重试")

// Recover 对“done 已成功、failed 失败”的场景规划一次恢复。
// orderOK 为 false 时模拟顺序颠倒（先重试后补偿），返回 ErrReversedOrder。
// 规则：
//  1. 先按逆拓扑序补偿，只补偿已成功、不可重入且有补偿动作的步骤；
//  2. 再从失败步重试，被补偿过的步骤必须重跑，可重入成功步直接跳过；
//  3. 顺序颠倒时，重试提交的不可重入步骤会被随后的补偿回退，必须再跑一遍。
func Recover(g *dag.Graph, done []string, failed string, s Strategy, orderOK bool) (Result, error) {
	res := Result{FirstPass: append([]string(nil), done...), Failed: failed, OrderOK: orderOK}
	order, err := g.Topo()
	if err != nil {
		return res, err
	}
	pos := map[string]int{}
	for i, n := range order {
		pos[n] = i
	}
	if _, ok := pos[failed]; !ok {
		return res, errors.New("失败步不在图中")
	}

	// 该补偿谁：Full 取全部已成功；CompensateThenRetry 只取已成功、
	// 不可重入且有补偿动作的步骤。RetryOnly 不补偿。
	undo := map[string]bool{}
	for _, n := range done {
		st := g.Step(n)
		if st == nil {
			return res, errors.New("步骤不在图中: " + n)
		}
		switch s {
		case Full:
			undo[n] = true
		case CompensateThenRetry:
			if st.NonReentrant && st.Comp != nil {
				undo[n] = true
			}
		}
	}
	for i := len(order) - 1; i >= 0; i-- { // 逆拓扑序
		if undo[order[i]] {
			res.Compensated = append(res.Compensated, order[i])
		}
	}

	switch s {
	case RetryOnly:
		// 只重试失败步，已成功步骤保持原样。
	case Full:
		// 重试从第一步开始：全部已成功步骤都重跑一次。
		res.Retried = append(res.Retried, done...)
	case CompensateThenRetry:
		// 被补偿的步骤已回退，必须重跑；可重入的成功步跳过。
		for _, n := range done {
			if undo[n] {
				res.Retried = append(res.Retried, n)
			}
		}
	default:
		return res, errors.New("未知策略")
	}

	if !orderOK {
		// 颠倒：重试先落地，随后补偿把刚重试提交的不可重入步骤又回退，
		// 这些步骤必须再跑一遍，重复执行随之增加。
		for _, n := range res.Compensated {
			for _, r := range res.Retried {
				if n == r {
					res.Retried = append(res.Retried, n)
					break
				}
			}
		}
		return res, ErrReversedOrder
	}
	return res, nil
}
