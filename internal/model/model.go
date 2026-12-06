// Package model 放任务编排共用的类型。
package model

import "errors"

var (
	ErrBadOption  = errors.New("参数非法")
	ErrCycle      = errors.New("存在循环依赖")
	ErrBudget     = errors.New("重试预算耗尽")
	ErrRejected   = errors.New("审批被拒绝")
	ErrIncomplete = errors.New("分支结果不完整")
)

// Step 是 DAG 的一个节点。
type Step struct {
	Name string
	Deps []string
	Fn   func() error
	Comp func() error
}

// Run 是一次执行记录。
type Run struct {
	ID     string
	Done   []string
	Failed string
}

// BranchState 是并行分支的终态。
type BranchState string

const (
	BranchSucceeded BranchState = "succeeded"
	BranchFailed    BranchState = "failed"
)

// BranchResult 是一条按分支记录的结果。
// Name 必填：汇总与重跑都要靠它定位是哪一支失败；只留一个总状态会丢失这个依据。
// Seq 是完成顺序（从 0 起），仅供对照旧的“最后完成”规则。
// Deps 是分支间依赖，用于重跑后确定哪些成功分支需要补算。
type BranchResult struct {
	Name  string
	State BranchState
	Seq   int
	Deps  []string
}

// Plan 是调度策略。
type Plan struct {
	Every  int  // 周期，单位秒
	Catch  bool // 停机后是否补跑
	MaxRun int  // 最多补跑几轮
}

// Gate 是审批闸门。
type Gate struct {
	Name    string
	Timeout int // 秒
	State   string
}
