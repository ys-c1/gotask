// Package dag 做拓扑排序与执行，支持从失败点续跑。
package dag

import (
	"fmt"

	"gotask/internal/model"
)

// Graph 是一组带依赖的步骤。
type Graph struct {
	steps  map[string]*model.Step
	order  []string
	strict bool
}

// New 建图。
func New() *Graph { return &Graph{steps: map[string]*model.Step{}} }

// Strict 打开严格模式：加入的步骤必须显式声明可重入性，否则 Add 报错。
// 可证明步骤必须声明自己是否可重入，队列不接受未声明步骤的重放。
func (g *Graph) Strict() *Graph {
	g.strict = true
	return g
}

// Add 加一个步骤。
func (g *Graph) Add(s model.Step) error {
	if s.Name == "" || s.Fn == nil {
		return fmt.Errorf("%w: 步骤定义不完整", model.ErrBadOption)
	}
	if _, ok := g.steps[s.Name]; ok {
		return fmt.Errorf("%w: 步骤重复 %s", model.ErrBadOption, s.Name)
	}
	if g.strict && s.Reentrant == model.ReentrantUnknown {
		return fmt.Errorf("%w: 步骤 %s 未声明可重入性", model.ErrUndeclared, s.Name)
	}
	cp := s
	g.steps[s.Name] = &cp
	g.order = append(g.order, s.Name)
	return nil
}

// Steps 返回已登记步骤的快照。
func (g *Graph) Steps() []model.Step {
	out := make([]model.Step, 0, len(g.order))
	for _, name := range g.order {
		out = append(out, *g.steps[name])
	}
	return out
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
