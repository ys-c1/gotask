// Package model 放任务编排共用的类型。
package model

import "errors"

var (
	ErrBadOption  = errors.New("参数非法")
	ErrCycle      = errors.New("存在循环依赖")
	ErrBudget     = errors.New("重试预算耗尽")
	ErrRejected   = errors.New("审批被拒绝")
	ErrNoPolicy   = errors.New("没有匹配的审批策略")
	ErrBadPolicy  = errors.New("审批策略配置非法")
	ErrNotPending = errors.New("闸门已不在待决状态")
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
	// Change 是闸门对应的变更风险事实；金额与影响面参与超时默认动作分档。
	Change Change
	// LastAction 记录过期后策略实际落下的默认动作，空表示尚未落动作。
	LastAction string
}

// Change 是一笔变更的风险事实。
type Change struct {
	// Amount 变更金额，单位元；负值或零视为无金额风险。
	Amount int64
	// BlastRadius 影响面，受影响系统/账户/数据对象数量。
	BlastRadius int
	// Subflow 非空时表示这是挂在主流程下的子流程，值为所属主流程名；
	// 子流程必须命中独立策略，禁止直接套用主流程分档。
	Subflow string
}
