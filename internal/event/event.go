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

// MatchTop 只返回命中规则中优先级最高的一条；同优先级取先注册者。
// 多条命中时必须只执行这一条，否则副作用（如扣库存）会重复。
func MatchTop(rules []Rule, topic string) (Rule, bool) {
	hit := Match(rules, topic)
	if len(hit) == 0 {
		return Rule{}, false
	}
	return hit[0], true
}

// Dispatch 对 topic 只执行优先级最高的一条命中规则，返回是否命中。
// 等价于对 Match 结果取第一条执行，保证同优先级时按注册顺序、不随机。
func Dispatch(rules []Rule, topic string, run func(handler string)) bool {
	top, ok := MatchTop(rules, topic)
	if !ok {
		return false
	}
	run(top.Handler)
	return true
}

// MutexGroups 返回需要互斥执行的规则集合：组内规则两两连通、
// 可能命中同一 topic，因此同组必须只执行优先级最高的一条。
// 只返回成员数大于 1 的组，组内按注册顺序排列。
func MutexGroups(rules []Rule) [][]Rule {
	parent := make([]int, len(rules))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	for i := range rules {
		for j := i + 1; j < len(rules); j++ {
			if overlap(rules[i].Topic, rules[j].Topic) {
				parent[find(i)] = find(j)
			}
		}
	}
	groups := map[int][]Rule{}
	for i, r := range rules {
		root := find(i)
		groups[root] = append(groups[root], r)
	}
	var out [][]Rule
	for _, g := range groups {
		if len(g) > 1 {
			out = append(out, g)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0].Topic < out[j][0].Topic })
	return out
}

// overlap 判断两个 pattern 是否可能命中同一 topic。
func overlap(a, b string) bool {
	pa, sa := strings.TrimSuffix(a, "*"), strings.HasSuffix(a, "*")
	pb, sb := strings.TrimSuffix(b, "*"), strings.HasSuffix(b, "*")
	switch {
	case sa && sb:
		return strings.HasPrefix(pa, pb) || strings.HasPrefix(pb, pa)
	case sa:
		return strings.HasPrefix(pb, pa)
	case sb:
		return strings.HasPrefix(pa, pb)
	default:
		return a == b
	}
}

func matchOne(pattern, topic string) bool {
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(topic, strings.TrimSuffix(pattern, "*"))
	}
	return pattern == topic
}

// Dedup 是事件去重表。
type Dedup struct {
	ttl  int
	seen map[string]int
}

// NewDedup 建去重表，ttl 为窗口长度（单位与 now 一致）。
func NewDedup(ttl int) (*Dedup, error) {
	if ttl <= 0 {
		return nil, model.ErrBadOption
	}
	return &Dedup{ttl: ttl, seen: map[string]int{}}, nil
}

// Seen 记录一次事件，返回是否重复。
func (d *Dedup) Seen(key string, now int) bool {
	if at, ok := d.seen[key]; ok && now-at < d.ttl {
		return true
	}
	d.seen[key] = now
	return false
}

// Len 返回窗口内的键数。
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
