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
