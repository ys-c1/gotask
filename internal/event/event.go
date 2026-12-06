// Package event 做外部事件匹配、去重与积压丢弃。
package event

import (
	"sort"
	"strings"

	"gotask/internal/model"
)

// Rule 是一条匹配规则，Pattern 支持末尾星号。
type Rule struct {
	Topic    string
	Priority int
	Handler  string
}

// Match 返回命中的规则，按优先级降序、同优先级按注册顺序。
func Match(rules []Rule, topic string) []Rule {
	var hit []Rule
	for _, r := range rules {
		if matchOne(r.Topic, topic) {
			hit = append(hit, r)
		}
	}
	sort.SliceStable(hit, func(i, j int) bool { return hit[i].Priority > hit[j].Priority })
	return hit
}

func matchOne(pattern, topic string) bool {
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(topic, strings.TrimSuffix(pattern, "*"))
	}
	return pattern == topic
}

// 去重窗口的取值区间是 (D, P]。
//
// 下界 D 是「上游重投的最大间隔」：窗口必须覆盖任意一条重投链的首投到末投，
// 否则固定窗口会在桶边界漏判——每条链内部每落一个桶边界就漏一票，
// 漏判比例约 (D/T)/(k-1)：T=4s、D=3s、k=5 时为 18.75%。
// 上界 P 是「同一 key 合法新事件的最小重发周期」：T 越过 P 会把真实的新事件误判为重复而丢弃。
// 两端的实测：T=D 时每条链必漏 1 次末投，T=D+ε 多余唤醒归零；
// T=P 时合法重发全放行，T=P+ε 时全部被误丢。
//
// 高峰期重投次数 k 变大，链跨度 (k-1)·g 变长，固定窗口即使取到 P 也会被撑破，
// 所以窗口长度按链跨度自适应，并在 P 处封顶：
//
//	window(key) = min(P, max(ttl, 链跨度 + ttl))
//
// 窗口起点是链首（事件时间戳），不按 epoch 分桶，因此边界处不会把一条链拆开。
type Dedup struct {
	ttl   int            // 基准窗口，取单次重投间隔 g 即可，单位与 now 一致
	max   int            // 窗口上限，对应合法重发周期 P；<=0 表示不设上限
	first map[string]int // 每条链的首投时间戳（窗口起点）
	last  map[string]int // 每条链最近一次投递时间戳
	seen  map[string]int
}

// NewDedup 建去重表，ttl 为窗口长度（单位与 now 一致）。
func NewDedup(ttl int) (*Dedup, error) {
	return NewDedupBounded(ttl, 0)
}

// NewDedupBounded 建带窗口上限的去重表。max 对应同一 key 的合法重发周期，
// 传 0 表示不设上限（只测重投场景时可用）。
func NewDedupBounded(ttl, max int) (*Dedup, error) {
	if ttl <= 0 {
		return nil, model.ErrBadOption
	}
	if max > 0 && max <= ttl {
		return nil, model.ErrBadOption
	}
	return &Dedup{
		ttl:   ttl,
		max:   max,
		first: map[string]int{},
		last:  map[string]int{},
		seen:  map[string]int{},
	}, nil
}

// Span 返回 key 当前重投链的跨度（首投到末投的时间差）。
func (d *Dedup) Span(key string) int {
	if _, ok := d.first[key]; !ok {
		return 0
	}
	return d.last[key] - d.first[key]
}

// Window 返回 key 当前生效的窗口长度：max(ttl, 链跨度 + ttl)，并以 max(即 P) 封顶。
//
// 链跨度随重投次数增长（投递 k 次即 (k-1) 段间隔），窗口随之上移；
// 这就是「按上游重投次数自适应」：固定值在高峰期一定不够，这里随链自然增长；
// max 给窗口封顶，避免越过合法重发周期 P 而误丢真实的新事件。
func (d *Dedup) Window(key string) int {
	w := d.ttl
	if _, ok := d.first[key]; ok {
		w = d.last[key] - d.first[key] + d.ttl
	}
	if d.max > 0 && w > d.max {
		w = d.max
	}
	return w
}

// Seen 记录一次事件，返回是否重复。
//
// now 是事件的时间戳（不是处理时刻），链首即窗口起点，随事件时间戳对齐。
// 同一条链在窗口内一律判重；now 距链首超出窗口时链断开，视为同一 key 的新一轮。
func (d *Dedup) Seen(key string, now int) bool {
	if first, ok := d.first[key]; ok && now >= first && now-first < d.Window(key) {
		if now > d.last[key] {
			d.last[key] = now
		}
		d.seen[key] = now
		return true
	}
	if first, ok := d.first[key]; ok && now < first {
		// 迟到的投递（事件时间早于链首）：不判重，也不让链首回退，
		// 否则会把后续真实事件拉进旧窗口而误丢。
		return false
	}
	// 超出窗口：重开一条链。
	d.first[key] = now
	d.last[key] = now
	d.seen[key] = now
	return false
}

// Len 返回已记录的键数。
func (d *Dedup) Len() int { return len(d.seen) }

// Overflow 决定积压时丢弃谁：先丢过期，再丢低优先级。
type Item struct {
	Key      string
	Priority int
	At       int
}

// Drop 返回应丢弃的下标序列，直到剩余数量不超过 keep。
func Drop(items []Item, keep, ttl, now int) []int {
	if keep < 0 {
		return nil
	}
	idx := make([]int, 0, len(items))
	for i := range items {
		idx = append(idx, i)
	}
	var dropped []int
	for len(items)-len(dropped) > keep && len(dropped) < len(items) {
		// 先找过期项
		pick := -1
		for _, i := range idx {
			if now-items[i].At >= ttl {
				pick = i
				break
			}
		}
		if pick < 0 {
			lowest := -1
			for _, i := range idx {
				if contains(dropped, i) {
					continue
				}
				if lowest < 0 || items[i].Priority < items[lowest].Priority {
					lowest = i
				}
			}
			pick = lowest
		}
		if pick < 0 {
			break
		}
		dropped = append(dropped, pick)
	}
	return dropped
}

func contains(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}
