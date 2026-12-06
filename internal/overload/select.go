package overload

import "sort"

// victimLess 报告候选 i 是否比 j 更应该被丢弃。
func victimLess(a, b Event, ia, ib int, now int) bool {
	ea, eb := a.Expired(now), b.Expired(now)
	if ea != eb {
		return ea // 过期的排在前面（true < false 在“更该丢”语义下成立）
	}
	if a.Value != b.Value {
		return a.Value < b.Value
	}
	if a.EnqueueAt != b.EnqueueAt {
		return a.EnqueueAt < b.EnqueueAt
	}
	return ia < ib
}

// SelectVictim 返回候选集合中最该丢弃的一个下标；空集合返回 -1。
// candidates 可以是“已排队事件 + 新到达事件”的拼接，因此选中下标可能
// 指向新来者自身（说明它比队列里所有事件都弱，尾丢它即可）。
func SelectVictim(candidates []Event, now int) int {
	best := -1
	for i := range candidates {
		if best < 0 || victimLess(candidates[i], candidates[best], i, best, now) {
			best = i
		}
	}
	return best
}

// SelectVictims 返回按丢弃优先序排列的 need 个下标（最该丢的在前）。
// need 超过候选数时返回全部下标。
func SelectVictims(candidates []Event, now, need int) []int {
	if need <= 0 || len(candidates) == 0 {
		return nil
	}
	order := make([]int, len(candidates))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		return victimLess(candidates[order[i]], candidates[order[j]], order[i], order[j], now)
	})
	if need > len(order) {
		need = len(order)
	}
	return order[:need]
}

// MinValue 返回候选中的最小价值分；空集合返回 0。报告上下文用。
func MinValue(es []Event) int {
	if len(es) == 0 {
		return 0
	}
	m := es[0].Value
	for _, e := range es[1:] {
		if e.Value < m {
			m = e.Value
		}
	}
	return m
}

// SelectVictimWithIncoming 是队列满时的高效裁决：在已排队事件 q 中选出
// 最该丢的一个，再与新到达者 in 比较。
//
// 返回 (qIdx, dropIncoming)：
//   - dropIncoming=false 且 qIdx>=0：淘汰 q[qIdx]，让 in 顶替入队；
//   - dropIncoming=true：到达者本身是最弱候选，应直接尾丢 in；
//   - q 为空时 qIdx=-1、dropIncoming=true（调用方在队列有空位时不会走到此路）。
//
// 语义与 “SelectVictim(append(q, in))” 完全一致，但不复制整个队列。
func SelectVictimWithIncoming(q []Event, in Event, now int) (qIdx int, dropIncoming bool) {
	best := SelectVictim(q, now)
	if best < 0 {
		return -1, true
	}
	if victimLess(in, q[best], len(q), best, now) {
		return best, true // 到达者比队列最弱项还弱 -> 丢到达者
	}
	return best, false
}
