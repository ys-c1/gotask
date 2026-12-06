// Package model 放任务编排共用的类型。
package model

import (
	"context"
	"errors"
)

var (
	ErrBadOption = errors.New("参数非法")
	ErrCycle     = errors.New("存在循环依赖")
	ErrBudget    = errors.New("重试预算耗尽")
	ErrRejected  = errors.New("审批被拒绝")
	ErrCancelled = errors.New("任务已取消")
)

// Step 是 DAG 的一个节点。
//
// Fn 与 Comp 都接收 context：取消信号经它传进每一步。正在等待的网络/IO
// 调用必须使用这个 ctx（如 http.NewRequestWithContext、select ctx.Done()、
// cancel.Wait），才能被取消打断；只置位不传 ctx 的调用打断不了。
//
// Effects 列出该步骤成功执行会产生的副作用（外部可见的写），如 "db.put"、
// "sms.send"、"file.tmp"。Effects 非空的步骤，每一次落笔前都必须经过
// cancel.BeforeWrite 的写前检查点；纯读步骤不需要写前检查点，但执行层仍会
// 在进入每个步骤前检查一次取消。
type Step struct {
	Name    string
	Deps    []string
	Fn      func(ctx context.Context) error
	Comp    func(ctx context.Context) error
	Effects []string
}

// Writes 报告该步骤是否有副作用，即是否必须带写前检查点。
func (s Step) Writes() bool { return len(s.Effects) > 0 }

// Run 是一次执行记录。
type Run struct {
	ID        string
	Done      []string
	Failed    string // 返回非取消错误的步骤
	Cancelled bool
	// Stopped 是因取消而未被进入的步骤（执行层检查点拦下的那个）。
	// 若取消发生在某一步内部，该步骤记在 Interrupted 与 Failed。
	Stopped string
	// Interrupted 是执行中途收到取消而返回的步骤，可能已产生部分副作用。
	// 它们不在 Done 中：是否补偿由调用方按业务语义决定。
	Interrupted []string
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
