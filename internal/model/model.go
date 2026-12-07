// Package model 放任务编排共用的类型。
package model

import "errors"

var (
	ErrBadOption = errors.New("参数非法")
	ErrCycle     = errors.New("存在循环依赖")
	ErrBudget    = errors.New("重试预算耗尽")
	ErrRejected  = errors.New("审批被拒绝")
	ErrUndeclared = errors.New("步骤未声明可重入性")
)

// Reentrancy 是步骤的可重入（幂等）声明，必须显式给出，队列不替步骤猜。
type Reentrancy int

const (
	// ReentrantUnknown 表示未声明：严格模式下拒绝入队重放。
	ReentrantUnknown Reentrancy = iota
	// Reentrant 可重入：携带稳定幂等键后重复执行不产生重复副作用。
	Reentrant
	// NonReentrant 不可重入：重复执行会重复写入，只能按检查点跳过或转死信。
	NonReentrant
)

// StepClass 是步骤类别。扫表类与资金类的重放策略各自独立，不能共用一套。
type StepClass string

const (
	ClassPure StepClass = "pure" // 只读/纯计算，无写副作用
	ClassScan StepClass = "scan" // 扫表回填类，区间键天然可重入
	ClassFund StepClass = "fund" // 资金额度类，重放须凭流水键证明
)

// Step 是 DAG 的一个节点。
type Step struct {
	Name string
	Deps []string
	Fn   func() error
	Comp func() error
	// Class 声明步骤类别，决定走哪一套重放策略。
	Class StepClass
	// Reentrant 显声明是否可重入；零值 ReentrantUnknown 视为未声明。
	Reentrant Reentrancy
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
