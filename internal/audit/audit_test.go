package audit

import (
	"errors"
	"testing"
	"time"

	"gotask/internal/clock"
	"gotask/internal/queue"
	"gotask/internal/schedule"
)

func nyDay(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) // 只用年月日
}

func newSched(t *testing.T, spec schedule.Spec, start time.Time) (*Scheduler, *queue.Log) {
	t.Helper()
	log := queue.NewLog()
	s, err := NewScheduler(clock.NewFake(start), spec, log)
	if err != nil {
		t.Fatal(err)
	}
	return s, log
}

// 跳变日补跑未批准时必须拒绝。
func TestJumpDayNeedsApproval(t *testing.T) {
	spec := schedule.Spec{Zone: "America/New_York", Hour: 1, Min: 30}
	s, _ := newSched(t, spec, time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC))
	c, err := s.Plan(nyDay(2026, 11, 1))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Manual {
		t.Fatal("秋季重复日必须人工确认")
	}
	if c.Reason.Skipped != nil || len(c.Reason.Repeated) != 2 {
		t.Fatalf("理由应列出两遍：%+v", c.Reason)
	}
	if _, err := s.Execute(c, nil); !errors.Is(err, ErrNeedApproval) {
		t.Fatalf("未批准应拒绝，实为 %v", err)
	}
	ap := NewApproval()
	_ = ap.Approve(c.Batch)
	if n, err := s.Execute(c, ap); err != nil || n != 2 {
		t.Fatalf("批准后应执行两遍：n=%d err=%v", n, err)
	}
}

// 普通日无需人工，直接执行。
func TestNormalDayNoApproval(t *testing.T) {
	spec := schedule.Spec{Zone: "Asia/Shanghai", Hour: 9, Min: 0}
	s, _ := newSched(t, spec, time.Date(2026, 5, 1, 1, 0, 0, 0, time.UTC))
	c, err := s.Plan(nyDay(2026, 5, 1))
	if err != nil {
		t.Fatal(err)
	}
	if c.Manual {
		t.Fatal("普通日不应要求人工")
	}
	if n, err := s.Execute(c, nil); err != nil || n != 1 {
		t.Fatalf("普通日应直接执行：n=%d err=%v", n, err)
	}
}

// 自动补齐不得重复扣款：已完成的键再次补跑必须被挡下。
func TestExecuteIsIdempotent(t *testing.T) {
	spec := schedule.Spec{Zone: "Asia/Shanghai", Hour: 9, Min: 0}
	s, _ := newSched(t, spec, time.Date(2026, 5, 1, 1, 0, 0, 0, time.UTC))
	c, err := s.Plan(nyDay(2026, 5, 1))
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Execute(c, nil); n != 1 {
		t.Fatalf("首轮应执行 1 次：%d", n)
	}
	// 模拟“自动补齐”再次触发同一天。
	c2, err := s.Plan(nyDay(2026, 5, 1))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.Execute(c2, nil); err != nil || n != 0 {
		t.Fatalf("重复补跑不应再执行：n=%d err=%v", n, err)
	}
}

// 调度间隔用单调时钟：拨墙上时钟（校时/时区）不影响已流逝间隔。
func TestMonotonicIgnoresWallJump(t *testing.T) {
	spec := schedule.Spec{Zone: "Asia/Shanghai", Hour: 9, Min: 0}
	s, _ := newSched(t, spec, time.Date(2026, 5, 1, 1, 0, 0, 0, time.UTC))
	s.MarkRun()
	fake := s.Clock().(*clock.Fake)
	period := time.Hour
	fake.Advance(period)
	if got := s.Progress(period); got != 1 {
		t.Fatalf("真实过去 1 个周期应算 1 轮，实为 %d", got)
	}
	// 墙上时钟被拨快 5 小时，间隔仍然只按单调时钟算。
	fake.JumpWall(5 * time.Hour)
	if got := s.Progress(period); got != 1 {
		t.Fatalf("拨表不应改变间隔计数，实为 %d", got)
	}
	fake.Advance(3 * period)
	if got := s.Progress(period); got != 4 {
		t.Fatalf("真实再走 3 个周期应共 4 轮，实为 %d", got)
	}
}

// 跳变日的跳过与重跑必须写进队列，事后可查。
func TestJumpRoundsAreQueued(t *testing.T) {
	spec := schedule.Spec{Zone: "America/New_York", Hour: 1, Min: 30, Fall: schedule.FallRunOnce}
	s, log := newSched(t, spec, time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC))
	if _, err := s.Plan(nyDay(2026, 11, 1)); err != nil {
		t.Fatal(err)
	}
	if got := log.Skipped("America/New_York", "2026-11-01"); len(got) != 1 {
		t.Fatalf("应查到被跳过的第二遍：%v", got)
	}
	if got := log.Repeated("America/New_York", "2026-11-01"); len(got) != 0 {
		t.Fatalf("只跑一遍时不应有重跑档：%v", got)
	}

	spec2 := schedule.Spec{Zone: "America/New_York", Hour: 1, Min: 30, Fall: schedule.FallRunTwice}
	s2, log2 := newSched(t, spec2, time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC))
	if _, err := s2.Plan(nyDay(2026, 11, 1)); err != nil {
		t.Fatal(err)
	}
	if got := log2.Repeated("America/New_York", "2026-11-01"); len(got) != 2 {
		t.Fatalf("两遍都跑时应留档 2 条重跑：%v", got)
	}
}

// 春季不存在时刻被跳过时，队列留一条 skip，事后可查。
func TestSpringSkipQueued(t *testing.T) {
	spec := schedule.Spec{Zone: "America/New_York", Hour: 2, Min: 30, Spring: schedule.SpringSkip}
	s, log := newSched(t, spec, time.Date(2026, 3, 8, 12, 0, 0, 0, time.UTC))
	if _, err := s.Plan(nyDay(2026, 3, 8)); err != nil {
		t.Fatal(err)
	}
	if got := log.Skipped("America/New_York", "2026-03-08"); len(got) != 1 {
		t.Fatalf("应查到被跳过的春季轮次：%v", got)
	}
}

// 顺延档仍属跳变日，批号为 jump，且执行后日志标 DST。
func TestSpringShiftBatch(t *testing.T) {
	spec := schedule.Spec{Zone: "America/New_York", Hour: 2, Min: 30}
	s, log := newSched(t, spec, time.Date(2026, 3, 8, 12, 0, 0, 0, time.UTC))
	c, err := s.Plan(nyDay(2026, 3, 8))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Manual || c.Batch != "America/New_York/2026-03-08/jump" {
		t.Fatalf("应归入跳变批：%+v", c)
	}
	ap := NewApproval()
	_ = ap.Approve(c.Batch)
	if n, err := s.Execute(c, ap); err != nil || n != 1 {
		t.Fatalf("顺延档批准后应执行一次：n=%d err=%v", n, err)
	}
	entries := log.Rounds(c.Batch)
	if len(entries) != 1 || !entries[0].DST || entries[0].Status != queue.Done {
		t.Fatalf("跳变执行应留 DST 标记：%+v", entries)
	}
}
