// Package dag 做拓扑排序与执行，支持从失败点续跑。
package dag

import (
	"fmt"
	"sort"

	"gotask/internal/model"
)

// Graph 是一组带依赖的步骤。
type Graph struct {
	steps map[string]*model.Step
	order []string
}

// New 建图。
func New() *Graph { return &Graph{steps: map[string]*model.Step{}} }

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

// Pairs 返回必须串行推进的步骤对 (上游, 下游)：下游在上游的重试窗口
// 关闭（成功或预算耗尽）之前不得开始。集合是依赖关系的传递闭包；
// 工程上只需在直接依赖边上设置放行屏障，传递对便自动成立。
func (g *Graph) Pairs() [][2]string {
	edges := map[string][]string{}
	for name, s := range g.steps {
		for _, d := range s.Deps {
			edges[d] = append(edges[d], name)
		}
	}
	var pairs [][2]string
	for _, src := range g.order {
		seen := map[string]bool{src: true}
		queue := []string{src}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, nx := range edges[cur] {
				if seen[nx] {
					continue
				}
				seen[nx] = true
				pairs = append(pairs, [2]string{src, nx})
				queue = append(queue, nx)
			}
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i][0] != pairs[j][0] {
			return pairs[i][0] < pairs[j][0]
		}
		return pairs[i][1] < pairs[j][1]
	})
	return pairs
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
