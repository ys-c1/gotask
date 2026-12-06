// Package replay 做死信重放的排序、分组、限速与断点续放。
//
// 排序规则有且只有三种，见 Rule：
//
//   - ByEnqueue：按入队序号 Seq 升序。这是当前有缺陷的实现。
//   - ByBusinessTime：按业务时间 At 升序（同时间按 Seq、Key 兜底）。
//     它修正了同组内的业务先后，但不看依赖拓扑，跨组会乱序。
//   - ByBusinessTimeTopo：先按分组依赖 DAG 分层，同层分组之间独立，
//     同组内按业务时间升序；再以 (At, Seq, Key) 作为确定性次序。
//     这是生产可用的规则。
//
// 为什么必须同时按业务时间与依赖拓扑排序：
//
//  1. 组内：同一分组的消息代表一条业务流，早业务时间必须先于晚业务时间
//     落地；仅按入队序会把晚到补录的消息排到前面，造成组内依赖倒序。
//  2. 组间：分组依赖 DAG 定义了“依赖组全部完成，依赖方才能开始”。
//     仅按业务时间全局排序会把不同分组交错，依赖组可能尚未完成，
//     依赖方的消息就已出队。
//  3. 任何满足以上两条偏序的线性化都不会倒置任何有依赖的边，因此按该
//     规则重放没有“因顺序导致的失败”；反过来，只要某条依赖边被倒置，
//     依赖方的消息就会失败。所以业务时间 + 依赖拓扑是必要且充分的。
package replay

import (
	"errors"
	"fmt"
	"hash/fnv"
	"sort"
)

// 错误。
var (
	ErrBadRule       = errors.New("重放规则非法")
	ErrNoGroup       = errors.New("分组名为空")
	ErrDupGroup      = errors.New("分组重复")
	ErrUnknownGroup  = errors.New("消息指向未知分组")
	ErrUnknownDep    = errors.New("依赖分组不存在")
	ErrGroupCycle    = errors.New("分组依赖成环")
	ErrSelfDep       = errors.New("分组依赖自身")
	ErrBadMessage    = errors.New("消息字段非法")
	ErrDupKey        = errors.New("消息 Key 重复")
	ErrBadCheckpoint = errors.New("断点与当前数据不匹配")
)

// Rule 是重放排序规则。
type Rule int

const (
	ByEnqueue Rule = iota
	ByBusinessTime
	ByBusinessTimeTopo
)

// String 返回规则名，便于日志与证据输出。
func (r Rule) String() string {
	switch r {
	case ByEnqueue:
		return "按入队序"
	case ByBusinessTime:
		return "按业务时间"
	case ByBusinessTimeTopo:
		return "按业务时间+依赖拓扑"
	default:
		return fmt.Sprintf("Rule(%d)", int(r))
	}
}

// Message 是死信队列里的一条消息。
type Message struct {
	Key   string // 幂等键，全局唯一
	Group string // 依赖分组（一条业务流）
	At    int64  // 业务时间，越大越晚
	Seq   int64  // 入队序号，越大越晚
}

// Group 是一个依赖分组；Deps 中的分组必须全部重放完成，本组才能开始。
type Group struct {
	Name string
	Deps []string
}

// Plan 是对一份死信数据的重放计划，建好后只读。
type Plan struct {
	rule     Rule
	groups   map[string]Group
	levels   [][]string           // 依赖层，同层可并发
	messages map[string][]Message // 组内按 (At, Seq, Key) 排好
	fp       uint64               // 数据指纹，断点必须匹配
	total    int
}

// Build 校验并构建重放计划。
func Build(rule Rule, groups []Group, msgs []Message) (*Plan, error) {
	if rule < ByEnqueue || rule > ByBusinessTimeTopo {
		return nil, ErrBadRule
	}
	seen := map[string]bool{}
	for _, g := range groups {
		if g.Name == "" {
			return nil, ErrNoGroup
		}
		if seen[g.Name] {
			return nil, fmt.Errorf("%w: %s", ErrDupGroup, g.Name)
		}
		seen[g.Name] = true
	}
	for _, g := range groups {
		for _, d := range g.Deps {
			if d == g.Name {
				return nil, fmt.Errorf("%w: %s", ErrSelfDep, g.Name)
			}
			if !seen[d] {
				return nil, fmt.Errorf("%w: %s -> %s", ErrUnknownDep, g.Name, d)
			}
		}
	}
	levels, err := groupLevels(groups)
	if err != nil {
		return nil, err
	}

	byGroup := map[string][]Message{}
	keys := map[string]bool{}
	for _, m := range msgs {
		if m.Key == "" || m.Group == "" {
			return nil, fmt.Errorf("%w: %+v", ErrBadMessage, m)
		}
		if !seen[m.Group] {
			return nil, fmt.Errorf("%w: %s", ErrUnknownGroup, m.Group)
		}
		if keys[m.Key] {
			return nil, fmt.Errorf("%w: %s", ErrDupKey, m.Key)
		}
		keys[m.Key] = true
		byGroup[m.Group] = append(byGroup[m.Group], m)
	}
	for name := range byGroup {
		sortMessages(byGroup[name])
	}

	gm := map[string]Group{}
	for _, g := range groups {
		deps := append([]string(nil), g.Deps...)
		sort.Strings(deps) // 去重并让指纹与书写顺序无关
		uniq := deps[:0]
		for i, d := range deps {
			if i == 0 || d != deps[i-1] {
				uniq = append(uniq, d)
			}
		}
		gm[g.Name] = Group{Name: g.Name, Deps: uniq}
	}

	all := append([]Message(nil), msgs...)
	sort.Slice(all, func(i, j int) bool { return all[i].Key < all[j].Key })
	fp := fingerprint(gm, all)

	return &Plan{
		rule:     rule,
		groups:   gm,
		levels:   levels,
		messages: byGroup,
		fp:       fp,
		total:    len(msgs),
	}, nil
}

func sortMessages(ms []Message) {
	sort.SliceStable(ms, func(i, j int) bool {
		if ms[i].At != ms[j].At {
			return ms[i].At < ms[j].At
		}
		if ms[i].Seq != ms[j].Seq {
			return ms[i].Seq < ms[j].Seq
		}
		return ms[i].Key < ms[j].Key
	})
}

func groupLevels(groups []Group) ([][]string, error) {
	indeg := map[string]int{}
	edges := map[string][]string{}
	order := make([]string, 0, len(groups))
	for _, g := range groups {
		order = append(order, g.Name)
		indeg[g.Name] = 0
	}
	for _, g := range groups {
		for _, d := range g.Deps {
			edges[d] = append(edges[d], g.Name)
			indeg[g.Name]++
		}
	}
	var ready []string
	for _, name := range order {
		if indeg[name] == 0 {
			ready = append(ready, name)
		}
	}
	var levels [][]string
	for len(ready) > 0 {
		levels = append(levels, append([]string(nil), ready...))
		next := map[string]bool{}
		for _, cur := range ready {
			for _, nx := range edges[cur] {
				indeg[nx]--
				if indeg[nx] == 0 {
					next[nx] = true
				}
			}
		}
		ready = nil
		for _, name := range order {
			if next[name] {
				ready = append(ready, name)
			}
		}
	}
	n := 0
	for _, lv := range levels {
		n += len(lv)
	}
	if n != len(order) {
		return nil, ErrGroupCycle
	}
	return levels, nil
}

func fingerprint(groups map[string]Group, msgs []Message) uint64 {
	h := fnv.New64a()
	for _, name := range sortedGroupNames(groups) {
		fmt.Fprintf(h, "G|%s|", name)
		for _, d := range groups[name].Deps {
			fmt.Fprintf(h, "%s,", d)
		}
		fmt.Fprint(h, "\n")
	}
	for _, m := range msgs {
		fmt.Fprintf(h, "M|%s|%s|%d|%d\n", m.Key, m.Group, m.At, m.Seq)
	}
	return h.Sum64()
}

func sortedGroupNames(groups map[string]Group) []string {
	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Rule 返回计划使用的排序规则。
func (p *Plan) Rule() Rule { return p.rule }

// Total 返回消息总数。
func (p *Plan) Total() int { return p.total }

// Levels 返回依赖分层（拷贝，调用方可以安全持有）。
func (p *Plan) Levels() [][]string {
	out := make([][]string, len(p.levels))
	for i, lv := range p.levels {
		out[i] = append([]string(nil), lv...)
	}
	return out
}

// GroupOrder 返回分组的全局调度顺序（层内注册序）。
func (p *Plan) GroupOrder() []string {
	var out []string
	for _, lv := range p.levels {
		out = append(out, lv...)
	}
	return out
}

// GroupMessages 返回某分组按业务时间排好的消息拷贝。
func (p *Plan) GroupMessages(name string) []Message {
	return append([]Message(nil), p.messages[name]...)
}

// Order 返回整份数据的确定性线性化顺序，供核对与证据输出。
// 同层分组对彼此独立，这里按注册序串联只是为了给出一条代表性总序。
func (p *Plan) Order() []Message {
	switch p.rule {
	case ByEnqueue:
		out := p.all()
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].Seq != out[j].Seq {
				return out[i].Seq < out[j].Seq
			}
			return out[i].Key < out[j].Key
		})
		return out
	case ByBusinessTime:
		out := p.all()
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].At != out[j].At {
				return out[i].At < out[j].At
			}
			if out[i].Seq != out[j].Seq {
				return out[i].Seq < out[j].Seq
			}
			return out[i].Key < out[j].Key
		})
		return out
	default:
		out := make([]Message, 0, p.total)
		for _, lv := range p.levels {
			for _, g := range lv {
				out = append(out, p.messages[g]...)
			}
		}
		return out
	}
}

func (p *Plan) all() []Message {
	out := make([]Message, 0, p.total)
	for _, g := range p.GroupOrder() {
		out = append(out, p.messages[g]...)
	}
	return out
}

// Checkpoint 是断点：每个分组已成功重放的消息条数。
// 组内按业务时间顺序推进，因此游标之前的一定是已完成的前缀。
type Checkpoint struct {
	Fingerprint uint64
	Cursors     map[string]int
	Completed   int
}

// NewCheckpoint 创建一个空断点。
func (p *Plan) NewCheckpoint() Checkpoint {
	return Checkpoint{Fingerprint: p.fp, Cursors: map[string]int{}, Completed: 0}
}

// Validate 检查断点能否安全续放。
//
// 关键约束：某分组已经有进度时，它的依赖组必须全部完成；否则说明断点
// 跨过了依赖屏障，继续放会把依赖倒序。
func (p *Plan) Validate(cp Checkpoint) error {
	if cp.Fingerprint != p.fp {
		return ErrBadCheckpoint
	}
	if cp.Cursors == nil {
		return ErrBadCheckpoint
	}
	sum := 0
	for name, cur := range cp.Cursors {
		if _, ok := p.groups[name]; !ok {
			return fmt.Errorf("%w: 未知分组 %s", ErrBadCheckpoint, name)
		}
		if cur < 0 || cur > len(p.messages[name]) {
			return fmt.Errorf("%w: 分组 %s 游标越界 %d", ErrBadCheckpoint, name, cur)
		}
		sum += cur
	}
	if sum != cp.Completed {
		return fmt.Errorf("%w: 完成计数不一致 %d != %d", ErrBadCheckpoint, cp.Completed, sum)
	}
	done := func(name string) bool {
		return cp.Cursors[name] >= len(p.messages[name])
	}
	for name, cur := range cp.Cursors {
		if cur == 0 {
			continue
		}
		// 一个分组只要有进度（哪怕已全部完成），它的依赖就必须全部完成。
		// 否则断点跨越了依赖屏障。
		for _, d := range p.groups[name].Deps {
			if cur > 0 && !done(d) {
				return fmt.Errorf("%w: 分组 %s 有进度但依赖 %s 未完成", ErrBadCheckpoint, name, d)
			}
		}
	}
	return nil
}

func (cp Checkpoint) clone() Checkpoint {
	cur := make(map[string]int, len(cp.Cursors))
	for k, v := range cp.Cursors {
		cur[k] = v
	}
	return Checkpoint{Fingerprint: cp.Fingerprint, Cursors: cur, Completed: cp.Completed}
}
