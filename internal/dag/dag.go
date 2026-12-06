// Package dag 做拓扑排序与执行，支持从失败点续跑、取消与检查点统计。
package dag

import (
	"context"
	"fmt"

	"gotask/internal/cancel"
	"gotask/internal/model"
)

// Graph 是一组带依赖的步骤。
type Graph struct {
	steps map[string]*model.Step
	order []string
	stats Stats
}

// Stats 是本次图运行的检查点计数。
//
// Entry 是执行层在每个步骤前做的检查（含“取消后不再进入下一个步骤”），
// Write 是步骤内部每次落笔前做的检查。两者都发生在写之前，所以任一步骤
// 产生副作用之前，至少会经过 Entry 一次；有写副作用的步骤还会经过 Write。
type Stats struct {
	Entry       int
	Write       int
	Entered     int
	Writes      int            // 真正执行的写次数
	EnteredBy   map[string]int // 每个步骤被进入的次数
	CompletedBy map[string]int // 每个步骤 Fn 返回 nil 的次数
	WriteBy     map[string]int // 每个步骤经检查点放行的写次数
}

// Total 是全部检查点次数。
func (s Stats) Total() int { return s.Entry + s.Write }

// Density 是“检查点密度”：每进入一个步骤平均经过的检查点次数。
func (s Stats) Density() float64 {
	if s.Entered == 0 {
		return 0
	}
	return float64(s.Total()) / float64(s.Entered)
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

// Steps 返回步骤定义（按注册顺序），供核对写前检查点覆盖。
func (g *Graph) Steps() []model.Step {
	out := make([]model.Step, 0, len(g.order))
	for _, name := range g.order {
		out = append(out, *g.steps[name])
	}
	return out
}

// Step 按名字取步骤定义。
func (g *Graph) Step(name string) (model.Step, bool) {
	s, ok := g.steps[name]
	if !ok {
		return model.Step{}, false
	}
	return *s, true
}

// NeedsWriteCheckpoint 返回必须带写前检查点的步骤名集合，按注册顺序。
// 规则：Effects 非空即会产生副作用；Fn 内任何写都必须先过 g.Write。
func (g *Graph) NeedsWriteCheckpoint() []string {
	var out []string
	for _, name := range g.order {
		if g.steps[name].Writes() {
			out = append(out, name)
		}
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

type stepKey struct{}

// Run 按拓扑序执行，遇到失败即停；skip 中的步骤会被跳过（已完成的步骤）。
// ctx 是取消通道：进入每个步骤前检查一次，取消后不再进入下一个步骤。
func (g *Graph) Run(ctx context.Context, skip map[string]bool) (*model.Run, error) {
	order, err := g.Topo()
	if err != nil {
		return nil, err
	}
	g.stats = Stats{EnteredBy: map[string]int{}, CompletedBy: map[string]int{}, WriteBy: map[string]int{}}
	run := &model.Run{ID: "run"}
	for _, name := range order {
		if skip != nil && skip[name] {
			continue
		}
		if err := cancel.Checkpoint(ctx); err != nil {
			run.Cancelled = true
			run.Stopped = name
			g.stats.Entry++
			return run, err
		}
		g.stats.Entry++
		g.stats.Entered++
		g.stats.EnteredBy[name]++
		stepCtx := context.WithValue(ctx, stepKey{}, name)
		if err := g.steps[name].Fn(stepCtx); err != nil {
			if cancel.IsCancelled(err) {
				run.Cancelled = true
				run.Interrupted = append(run.Interrupted, name)
			} else if cancel.Cancelled(ctx) {
				// 步骤返回业务错误的同时取消已置位：不再继续往下跑。
				run.Cancelled = true
				run.Interrupted = append(run.Interrupted, name)
			}
			run.Failed = name
			return run, err
		}
		g.stats.CompletedBy[name]++
		run.Done = append(run.Done, name)
	}
	return run, nil
}

// Write 是步骤内部落笔的统一入口：写前检查点 + 计数。
// 步骤的 Fn 应把每一次写都包进来，而不是先写再检查。
func (g *Graph) Write(ctx context.Context, write func() error) error {
	if err := cancel.BeforeWrite(ctx, write); err != nil {
		return err
	}
	name, _ := ctx.Value(stepKey{}).(string)
	g.stats.Write++
	g.stats.Writes++
	g.stats.WriteBy[name]++
	return nil
}

// Stats 返回最近一次 Run 的检查点计数。
func (g *Graph) Stats() Stats { return g.stats }

// MissingWriteCheckpoint 审计最近一次 Run：返回声明了 Effects、确实被进入、
// 却没有任何写经过写前检查点的步骤。非空说明该步骤把写绕过了 g.Write，
// 取消在它的写前不会被观察到。
//
// 判定依据是“该步骤的 Fn 返回了 nil”——它完整执行却一次写前检查点都没有，
// 只有两种可能：它没写（但声明了 Effects），或它的写没经过检查点。后者是
// 真漏洞，前者是声明不准，两种都该修。
func (g *Graph) MissingWriteCheckpoint() []string {
	var out []string
	for _, name := range g.order {
		if !g.steps[name].Writes() || g.stats.CompletedBy[name] == 0 {
			continue
		}
		if g.stats.WriteBy[name] == 0 {
			out = append(out, name)
		}
	}
	return out
}

// Compensate 逆序执行已完成步骤的补偿，返回执行了几步。
// 补偿同样会写，所以每一步补偿前都经过取消检查点；已取消时返回 0，
// 中途取消则停止，不再发起后续补偿写。
func (g *Graph) Compensate(ctx context.Context, done []string) int {
	n := 0
	for i := len(done) - 1; i >= 0; i-- {
		if err := cancel.Checkpoint(ctx); err != nil {
			g.stats.Entry++
			break
		}
		g.stats.Entry++
		if c := g.steps[done[i]].Comp; c != nil {
			_ = c(ctx)
			n++
		}
	}
	return n
}
