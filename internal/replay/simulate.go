package replay

import (
	"fmt"
	"sort"
)

// Cause 是一次顺序导致的失败分类。
type Cause int

const (
	CauseNone        Cause = iota
	CauseWithinGroup       // 同组业务时间倒置
	CauseDependency        // 依赖组尚未全部完成
)

func (c Cause) String() string {
	switch c {
	case CauseWithinGroup:
		return "组内乱序"
	case CauseDependency:
		return "依赖未就绪"
	default:
		return "无"
	}
}

// Failure 是仿真中的一条失败。
type Failure struct {
	Message Message
	Cause   Cause
}

// SimResult 是某种顺序的仿真结果。
type SimResult struct {
	Rule        Rule
	Total       int
	Succeeded   int
	Failed      int
	WithinGroup int
	Dependency  int
	Failures    []Failure
}

// SuccessRate 返回成功占比（0~1）。
func (s SimResult) SuccessRate() float64 {
	if s.Total == 0 {
		return 0
	}
	return float64(s.Succeeded) / float64(s.Total)
}

// Simulate 用业务语义仿真一种线性化顺序。
//
// 语义（与 Plan 的调度约束一一对应）：
//   - 组内：同一分组的消息必须按业务时间升序生效，后到但业务时间更早
//     的消息会被判为组内乱序失败。
//   - 组间：依赖分组必须整组完成，依赖方才允许执行。
//
// 失败的消息不改变任何组的进度，因此后面的消息仍可能成功，这与逐条
// 重放、失败跳过的实际表现一致。
func Simulate(p *Plan, order []Message) SimResult {
	res := SimResult{Rule: p.rule, Total: len(order)}
	total := map[string]int{}
	for name, ms := range p.messages {
		total[name] = len(ms)
	}
	applied := map[string]int{}
	appliedAt := map[string]int64{}

	for _, m := range order {
		cause := CauseNone
		if last, ok := appliedAt[m.Group]; ok && m.At < last {
			cause = CauseWithinGroup
		} else {
			for _, d := range p.groups[m.Group].Deps {
				if applied[d] < total[d] {
					cause = CauseDependency
					break
				}
			}
		}
		if cause != CauseNone {
			res.Failed++
			if cause == CauseWithinGroup {
				res.WithinGroup++
			} else {
				res.Dependency++
			}
			res.Failures = append(res.Failures, Failure{Message: m, Cause: cause})
			continue
		}
		res.Succeeded++
		applied[m.Group]++
		if m.At > appliedAt[m.Group] {
			appliedAt[m.Group] = m.At
		}
	}
	return res
}

// Workload 是一份可复现的死信数据与场景描述。
type Workload struct {
	Groups   []Group
	Messages []Message
}

// SampleWorkload 生成一份可复现的对照场景（基准数据 B）：
//
//	流水线 A->B，A 为上游、B 依赖 A，共 2000 条，A/B 各一半。
//
//	A 的消息业务时间依次递增，A 按业务时间入队。B 的 latePct 比例消息
//	是“补录”：业务时间落在 A 区间内（早于尚未完成的 A 消息），入队时
//	却被补在 B 队尾；B 其余消息业务时间排在 A 之后。
//
//	在这份数据上（latePct=60，共 600 条补录）：
//	  - 按入队序失败 600 条（30%）：补录消息排在 B 的正常消息之后，
//	    业务时间却更早，组内业务时间倒序（实测全部归为组内乱序）。
//	  - 仅按业务时间失败 600 条（30%）：补录消息按业务时间被排进 A
//	    完成之前，依赖屏障被打破（实测全部归为依赖未就绪）。
//	  - 业务时间+依赖拓扑 0 失败（100% 成功）：B 整组排在 A 整组之后，
//	    组内按业务时间，补录消息回落到正确位置。
//
// 两种基线的失败条数相同、维度不同：入队序输在组内业务先后，业务
// 时间输在依赖屏障。只补一个维度都到不了 100%。
func SampleWorkload(total int, latePct int) Workload {
	if total <= 0 {
		total = 2000
	}
	if latePct < 0 || latePct > 100 {
		latePct = 60
	}
	groups := []Group{
		{Name: "A"},
		{Name: "B", Deps: []string{"A"}},
	}
	aCount := total / 2
	bCount := total - aCount

	var aMsgs []Message
	for i := 0; i < aCount; i++ {
		aMsgs = append(aMsgs, Message{Key: fmt.Sprintf("A-%03d", i), Group: "A", At: int64(i)})
	}
	// B 中前 lateCount 条是补录消息：业务时间落在 A 区间内、且严格小于
	// A 的最后时刻；正常消息业务时间排在 A 之后。
	lateCount := bCount * latePct / 100
	var bNormal, bLate []Message
	span := int64(aCount/2 - 2) // 保证补录业务时间 < aCount-1
	for i := 0; i < bCount; i++ {
		m := Message{Key: fmt.Sprintf("B-%03d", i), Group: "B"}
		if i < lateCount {
			div := int64(lateCount)
			if div == 0 {
				div = 1
			}
			m.At = int64(aCount/2) + int64(i)*span/div
			bLate = append(bLate, m)
		} else {
			m.At = int64(aCount + i)
			bNormal = append(bNormal, m)
		}
	}
	// 入队：A 整组完（其中 A 的晚到消息也在队尾）→ B 整组完。
	// 这里为了单独观察组内维度，A 不额外制造晚到；B 的补录在 B 队尾。
	var queue []Message
	queue = append(queue, aMsgs...)
	queue = append(queue, bNormal...)
	queue = append(queue, bLate...)
	for i := range queue {
		queue[i].Seq = int64(i)
	}
	sort.SliceStable(queue, func(i, j int) bool { return queue[i].Seq < queue[j].Seq })
	return Workload{Groups: groups, Messages: queue}
}
