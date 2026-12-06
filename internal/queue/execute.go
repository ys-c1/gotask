package queue

import (
	"fmt"

	"gotask/internal/dag"
	"gotask/internal/model"
)

// Handler 是一个 DAG 步骤的实际执行函数。消息只持久化步骤名与依赖，
// 函数体由消费侧按名字注册（序列化边界不携带 func）。
type Handler func() error

// Registry 是步骤名 -> 处理器的注册表。
type Registry map[string]Handler

// NewRegistry 建空注册表。
func NewRegistry() Registry { return Registry{} }

// Register 注册一个步骤处理器；重名注册会覆盖（便于测试替换）。
func (r Registry) Register(name string, h Handler) { r[name] = h }

// Has 报告步骤名是否已注册。
func (r Registry) Has(name string) bool {
	_, ok := r[name]
	return ok
}

// Execute 把解码后的任务装配成 DAG 并按拓扑序执行。
// 消息兼容性只保证“结构可读、字段不丢”；能否执行还取决于步骤处理器是否注册。
// 返回的 Run 在某步失败时非空且 Failed 为失败步骤名（与 dag.Graph.Run 一致）。
func Execute(t *Task, reg Registry) (*model.Run, error) {
	if t == nil {
		return nil, fmt.Errorf("%w: 任务为空", ErrMalformedMessage)
	}
	g := dag.New()
	for _, s := range t.Steps {
		h, ok := reg[s.Name]
		if !ok || h == nil {
			return nil, fmt.Errorf("%w: 步骤 %q 没有注册处理器", model.ErrBadOption, s.Name)
		}
		deps := append([]string(nil), s.Deps...)
		if err := g.Add(model.Step{Name: s.Name, Deps: deps, Fn: h}); err != nil {
			return nil, err
		}
	}
	return g.Run(nil)
}

// ExecResult 是单条任务的执行核对结果。
type ExecResult struct {
	Success    bool
	Done       []string
	FailedStep string
	Err        string
}

// ExecuteRecord 执行任务并把结果收敛成可统计的记录（不把 error 当异常抛出）。
func ExecuteRecord(t *Task, reg Registry) ExecResult {
	run, err := Execute(t, reg)
	out := ExecResult{}
	if run != nil {
		out.Done = append([]string(nil), run.Done...)
		out.FailedStep = run.Failed
	}
	if err != nil {
		out.Err = err.Error()
		return out
	}
	out.Success = true
	return out
}
