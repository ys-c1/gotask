// Package model 放任务编排共用的类型。
package model

import "errors"

var (
	ErrBadOption      = errors.New("参数非法")
	ErrCycle          = errors.New("存在循环依赖")
	ErrBudget         = errors.New("重试预算耗尽")
	ErrRejected       = errors.New("审批被拒绝")
	ErrOutsideWindow  = errors.New("数据版本超出兼容窗口，拒绝执行")
	ErrVersionUnknown = errors.New("数据版本未登记，等待下一轮")
	ErrEmpty          = errors.New("队列已空")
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
