// Package audit 用单调时钟驱动调度，并对跳变日的补跑设人工闸门。
package audit

import (
	"fmt"
	"time"

	"gotask/internal/clock"
	"gotask/internal/model"
	"gotask/internal/queue"
	"gotask/internal/schedule"
)

// ErrNeedApproval 表示跳变日补跑尚未人工确认。
var ErrNeedApproval = fmt.Errorf("%w: 跳变日补跑需人工确认", model.ErrRejected)

// Reason 是单个跳变日的补跑申请理由，必须人工批准。
type Reason struct {
	Day      time.Time
	Ahead    bool
	Skipped  []string // 被跳过的原时键
	Repeated []string // 被重跑的键
}

func (r Reason) String() string {
	dir := "秋季向回拨"
	if r.Ahead {
		dir = "春季向前跳"
	}
	return fmt.Sprintf("%s %s：跳过 %d 轮，重跑 %d 轮",
		r.Day.Format("2006-01-02"), dir, len(r.Skipped), len(r.Repeated))
}

// CatchUp 是一次待执行的补跑。
type CatchUp struct {
	Batch  string
	Slots  []schedule.Slot
	Reason Reason // 为空表示普通档
	Manual bool
}

// Scheduler 用单调时钟算间隔，墙上时钟只用于展示。
type Scheduler struct {
	clk   clock.Clock
	log   *queue.Log
	spec  schedule.Spec
	lastM int64 // 上一轮真实执行时刻（单调纳秒）
}

// NewScheduler 建调度器。每轮间隔 period 由单调时钟度量，墙上时钟不参与。
func NewScheduler(clk clock.Clock, spec schedule.Spec, log *queue.Log) (*Scheduler, error) {
	s, err := spec.Validate()
	if err != nil {
		return nil, err
	}
	return &Scheduler{clk: clk, log: log, spec: s}, nil
}

// Clock 暴露时钟，便于外部核对单调与墙上的差异。
func (s *Scheduler) Clock() clock.Clock { return s.clk }

// Progress 返回自上一轮以来真实流逝的间隔数。
func (s *Scheduler) Progress(period time.Duration) int {
	return schedule.Missed(int(s.lastM), int(s.clk.MonotonicNS()), int(period.Nanoseconds()))
}

// MarkRun 更新上一轮执行时刻（单调）。
func (s *Scheduler) MarkRun() { s.lastM = s.clk.MonotonicNS() }

// Now 返回墙上时间，仅用于展示与对账。
func (s *Scheduler) Now() time.Time { return s.clk.Wall() }

// Plan 为本地日 day 生成补跑申请。
//
// 规则：
//  1. 普通日：自动入队，无需人工。
//  2. 跳变日：入队写留档，但整批挂起，等待人工确认；自动补齐可能
//     重复扣款，所以必须人工点过。
//  3. 入队幂等：同一 UTC 键只入队一次，补跑不会双跑。
func (s *Scheduler) Plan(day time.Time) (*CatchUp, error) {
	dp, err := schedule.PlanDay(s.spec, day)
	if err != nil {
		return nil, err
	}
	s.log.Admit(dp, s.Now())
	c := &CatchUp{Batch: batchID(dp), Slots: dp.Slots, Manual: dp.Manual}
	if dp.Manual {
		c.Reason = Reason{Day: dp.Day, Ahead: dp.Jump.Ahead}
		for _, sl := range dp.Jump.Skipped {
			c.Reason.Skipped = append(c.Reason.Skipped, sl.Key)
		}
		for _, sl := range dp.Jump.Repeated {
			c.Reason.Repeated = append(c.Reason.Repeated, sl.Key)
		}
	}
	return c, nil
}

// batchID 取当天每一轮的批次号。跳变日整批归到 jump 批，普通日归 normal 批。
func batchID(dp *schedule.DayPlan) string {
	if len(dp.Slots) > 0 {
		return dp.Slots[0].BatchID
	}
	suffix := "normal"
	if dp.Jump != nil {
		suffix = "jump"
	}
	return dp.Spec.Zone + "/" + dp.Day.Format("2006-01-02") + "/" + suffix
}

// Approval 是人工确认闸门。
type Approval struct {
	approved map[string]bool
	rejected map[string]bool
}

// NewApproval 建闸门。
func NewApproval() *Approval {
	return &Approval{approved: map[string]bool{}, rejected: map[string]bool{}}
}

// Approve 人工批准跳变日补跑。
func (a *Approval) Approve(batch string) error { return a.set(batch, true) }

// Reject 人工拒绝跳变日补跑。
func (a *Approval) Reject(batch string) error { return a.set(batch, false) }

func (a *Approval) set(batch string, ok bool) error {
	if batch == "" {
		return fmt.Errorf("%w: 批次为空", model.ErrBadOption)
	}
	if ok {
		a.approved[batch] = true
		delete(a.rejected, batch)
	} else {
		a.rejected[batch] = true
		delete(a.approved, batch)
	}
	return nil
}

// Granted 判断批次是否已获人工批准。
func (a *Approval) Granted(batch string) bool { return a.approved[batch] }

// Execute 执行一次补跑。跳变档必须先由 Approval 批准。
//
// 规则：
//   - 秋季第二遍（KindFallSecond）是同一计划时刻多出的一遍，已由规划
//     显式标出，执行它属于预期内的重跑；需要人工确认，但不计为
//     “自动补齐”导致的重复扣款。
//   - 执行前用队列 Guard 检查，已完成的轮次会被挡下，避免自动补齐重复扣款。
//   - 返回新完成的轮次数。
func (s *Scheduler) Execute(c *CatchUp, ap *Approval) (int, error) {
	if c.Manual {
		if ap == nil || !ap.Granted(c.Batch) {
			return 0, ErrNeedApproval
		}
	}
	fresh, _ := s.log.Guard(c.Slots)
	keys := make([]string, 0, len(fresh))
	for _, sl := range fresh {
		if !sl.Skip { // 跳过档不入执行
			keys = append(keys, sl.Key)
		}
	}
	n := s.log.Finish(keys, s.Now())
	s.MarkRun()
	return n, nil
}

// Executed 返回全部队列留痕。
func (s *Scheduler) Executed() []queue.Entry { return s.log.All() }
