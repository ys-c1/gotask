// Package dag 做拓扑排序与执行，支持从失败点续跑。
package dag

import (
	"fmt"

	"gotask/internal/model"
)

// 补偿动作取值，供报告与死信队列归因。
const (
	// ActionReverse 对已完成步骤执行逆序补偿。
	ActionReverse = "reverse"
	// ActionProbeRevert 失败步回查确认副作用存在并补偿成功。
	ActionProbeRevert = "probe-revert"
	// ActionProbeClean 失败步回查确认副作用不存在，无需补偿。
	ActionProbeClean = "probe-clean"
	// ActionProbeUnknown 失败步回查无法判定，进死信队列。
	ActionProbeUnknown = "probe-unknown"
	// ActionProbeFailed 失败步回查本身报错，进死信队列。
	ActionProbeFailed = "probe-failed"
	// ActionCompFailed 补偿执行失败，进死信队列。
	ActionCompFailed = "comp-failed"
	// ActionNoProbe 失败步没有回查入口，半完成状态无法认领，进死信队列。
	ActionNoProbe = "no-probe"
	// ActionNoComp 步骤有副作用但没有补偿函数，进死信队列。
	ActionNoComp = "no-comp"
)

// DLQEntry 是补偿阶段产生的一条死信。由上层入队，dag 不持有队列。
type DLQEntry struct {
	RunID  string
	Step   string
	Action string
	Reason string
}

// StepOutcome 是单个步骤的补偿结果。
type StepOutcome struct {
	Step   string
	Action string
	OK     bool
	Err    string
}

// Report 是一次完整补偿的结果。
type Report struct {
	RunID     string
	Outcomes  []StepOutcome
	DLQ       []DLQEntry
	Reverted  int // 实际完成回滚的步数（含失败步）
	Probed    int // 对失败步执行回查的次数
	Ambiguous int // 无法自动认领、转人工的步数
}

// Graph 是一组带依赖的步骤。
type Graph struct {
	steps map[string]*model.Step
	order []string
}

// New 建图。
func New() *Graph { return &Graph{steps: make(map[string]*model.Step)} }

// Add 加一个步骤。
func (g *Graph) Add(s model.Step) error {
	if s.Name == "" || s.Fn == nil {
		return fmt.Errorf("%w: 步骤定义不完整", model.ErrBadOption)
	}
	if _, ok := g.steps[s.Name]; ok {
		return fmt.Errorf("%w: 步骤重复 %s", model.ErrBadOption, s.Name)
	}
	cp := s
	g.steps[s.Name] = &cp
	g.order = append(g.order, s.Name)
	return nil
}

// Topo 返回拓扑序，有环时报错。
func (g *Graph) Topo() ([]string, error) {
	indeg := map[string]int{}
	edges := map[string][]string{}
	for name, s := range g.steps {
		indeg[name] += 0
		for _, d := range s.Deps {
			if _, ok := g.steps[d]; !ok {
				return nil, fmt.Errorf("%w: 依赖缺失 %s", model.ErrBadOption, d)
			}
			edges[d] = append(edges[d], name)
			indeg[name]++
		}
	}
	var ready []string
	for _, name := range g.order {
		if indeg[name] == 0 {
			ready = append(ready, name)
		}
	}
	var out []string
	for len(ready) > 0 {
		cur := ready[0]
		ready = ready[1:]
		out = append(out, cur)
		for _, nx := range edges[cur] {
			indeg[nx]--
			if indeg[nx] == 0 {
				ready = append(ready, nx)
			}
		}
	}
	if len(out) != len(g.steps) {
		return nil, model.ErrCycle
	}
	return out, nil
}

// Run 按拓扑序执行，遇到失败即停；skip 中的步骤会被跳过（已完成的步骤）。
func (g *Graph) Run(skip map[string]bool) (*model.Run, error) {
	order, err := g.Topo()
	if err != nil {
		return nil, err
	}
	run := &model.Run{ID: "run"}
	for _, name := range order {
		if skip != nil && skip[name] {
			continue
		}
		if err := g.steps[name].Fn(); err != nil {
			run.Failed = name
			return run, err
		}
		run.Done = append(run.Done, name)
	}
	return run, nil
}

// Compensate 逆序执行已完成步骤的补偿，返回执行了几步。
//
// 历史语义：只遍历 done，失败步自身没有补偿入口，半完成状态无人认领。
// 新代码请使用 CompensateRun，它把失败步纳入补偿集合并先做状态回查。
func (g *Graph) Compensate(done []string) int {
	n := 0
	for i := len(done) - 1; i >= 0; i-- {
		if c := g.steps[done[i]].Comp; c != nil {
			_ = c()
			n++
		}
	}
	return n
}

// CompensateRun 对一次执行做完整补偿。
//
// 补偿集合 = 已完成步骤（逆序回滚）+ 失败步自身（先回查再决定）。
// 失败步的处理规则：
//   - 注册了 Check：回查为 present 才补偿；absent 视为干净；unknown 或回查报错进死信；
//   - 未注册 Check：无法判定副作用是否发生，进死信，禁止猜测式回滚；
//   - 补偿函数缺失或执行报错：进死信。
//
// 任何单步失败都不中断后续补偿，所有未认领项都体现在 Report.DLQ 中。
func (g *Graph) CompensateRun(run *model.Run) *Report {
	rep := &Report{RunID: run.ID}

	// 失败步先处理：它位于执行序最后，其回查结论决定后续逆序回滚是否安全。
	if run.Failed != "" {
		g.compensateFailed(run, rep)
	}

	// 已完成步骤逆序回滚。
	for i := len(run.Done) - 1; i >= 0; i-- {
		name := run.Done[i]
		s := g.steps[name]
		if s == nil {
			continue
		}
		if s.Comp == nil {
			// 无补偿函数的只读/无副作用步骤不算异常，跳过即可。
			continue
		}
		if err := s.Comp(); err != nil {
			rep.Ambiguous++
			rep.Outcomes = append(rep.Outcomes, StepOutcome{
				Step: name, Action: ActionCompFailed, OK: false, Err: err.Error(),
			})
			rep.DLQ = append(rep.DLQ, DLQEntry{
				RunID: run.ID, Step: name, Action: ActionCompFailed, Reason: err.Error(),
			})
			continue
		}
		rep.Reverted++
		rep.Outcomes = append(rep.Outcomes, StepOutcome{Step: name, Action: ActionReverse, OK: true})
	}
	return rep
}

func (g *Graph) compensateFailed(run *model.Run, rep *Report) {
	name := run.Failed
	s := g.steps[name]
	if s == nil {
		rep.Ambiguous++
		rep.DLQ = append(rep.DLQ, DLQEntry{
			RunID: run.ID, Step: name, Action: ActionNoProbe, Reason: "步骤定义不存在",
		})
		return
	}
	if s.Check == nil {
		rep.Ambiguous++
		rep.Outcomes = append(rep.Outcomes, StepOutcome{Step: name, Action: ActionNoProbe, OK: false})
		rep.DLQ = append(rep.DLQ, DLQEntry{
			RunID: run.ID, Step: name, Action: ActionNoProbe,
			Reason: "失败步没有回查入口，半完成状态无法自动认领",
		})
		return
	}

	rep.Probed++
	state, err := s.Check()
	if err != nil {
		rep.Ambiguous++
		rep.Outcomes = append(rep.Outcomes, StepOutcome{
			Step: name, Action: ActionProbeFailed, OK: false, Err: err.Error(),
		})
		rep.DLQ = append(rep.DLQ, DLQEntry{
			RunID: run.ID, Step: name, Action: ActionProbeFailed,
			Reason: "回查接口报错: " + err.Error(),
		})
		return
	}

	switch state {
	case model.EffectAbsent:
		rep.Outcomes = append(rep.Outcomes, StepOutcome{Step: name, Action: ActionProbeClean, OK: true})
	case model.EffectPresent:
		if s.Comp == nil {
			rep.Ambiguous++
			rep.Outcomes = append(rep.Outcomes, StepOutcome{Step: name, Action: ActionNoComp, OK: false})
			rep.DLQ = append(rep.DLQ, DLQEntry{
				RunID: run.ID, Step: name, Action: ActionNoComp,
				Reason: "回查确认副作用存在，但步骤没有补偿函数",
			})
			return
		}
		if err := s.Comp(); err != nil {
			rep.Ambiguous++
			rep.Outcomes = append(rep.Outcomes, StepOutcome{
				Step: name, Action: ActionCompFailed, OK: false, Err: err.Error(),
			})
			rep.DLQ = append(rep.DLQ, DLQEntry{
				RunID: run.ID, Step: name, Action: ActionCompFailed, Reason: err.Error(),
			})
			return
		}
		rep.Reverted++
		rep.Outcomes = append(rep.Outcomes, StepOutcome{Step: name, Action: ActionProbeRevert, OK: true})
	case model.EffectUnknown:
		rep.Ambiguous++
		rep.Outcomes = append(rep.Outcomes, StepOutcome{Step: name, Action: ActionProbeUnknown, OK: false})
		rep.DLQ = append(rep.DLQ, DLQEntry{
			RunID: run.ID, Step: name, Action: ActionProbeUnknown,
			Reason: "回查无法判定副作用状态，禁止猜测式回滚",
		})
	default:
		rep.Ambiguous++
		rep.Outcomes = append(rep.Outcomes, StepOutcome{Step: name, Action: ActionProbeFailed, OK: false, Err: "非法回查状态: " + state})
		rep.DLQ = append(rep.DLQ, DLQEntry{
			RunID: run.ID, Step: name, Action: ActionProbeFailed,
			Reason: "回查返回非法状态: " + state,
		})
	}
}

// CompensationSet 返回一次执行必须补偿的步骤集合：
// 已完成步骤加上失败步自身（去重，保持执行序）。
func (g *Graph) CompensationSet(run *model.Run) []string {
	seen := map[string]bool{}
	var out []string
	for _, name := range run.Done {
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	if run.Failed != "" && !seen[run.Failed] {
		out = append(out, run.Failed)
	}
	return out
}

// ProbeSet 返回必须注册回查（Check）的步骤集合：
// 所有带外部副作用的步骤——它们都可能在调用边界失败并留下半完成状态。
// 判定依据：注册了补偿函数即视为有外部副作用。
func (g *Graph) ProbeSet() []string {
	var out []string
	for _, name := range g.order {
		if s := g.steps[name]; s != nil && s.Comp != nil {
			out = append(out, name)
		}
	}
	return out
}
