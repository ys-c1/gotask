// Package model 放任务编排共用的类型。
package model

import "errors"

var (
	ErrBadOption = errors.New("参数非法")
	ErrCycle     = errors.New("存在循环依赖")
	ErrBudget    = errors.New("重试预算耗尽")
	ErrRejected  = errors.New("审批被拒绝")
)

// 步骤外部副作用的回查状态。
const (
	// EffectAbsent 回查确认副作用未发生，无需补偿。
	EffectAbsent = "absent"
	// EffectPresent 回查确认副作用已发生，必须补偿。
	EffectPresent = "present"
	// EffectUnknown 回查无法判定（超时/接口不确定），禁止猜测，转人工。
	EffectUnknown = "unknown"
)

// Step 是 DAG 的一个节点。
type Step struct {
	Name string
	Deps []string
	Fn   func() error
	Comp func() error
	// Check 回查本步骤的外部副作用是否已发生。
	// 失败步补偿前必须回查；不注册 Check 的步骤一旦失败，
	// 其半完成状态无法判定，直接进入死信队列。
	Check func() (string, error)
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
