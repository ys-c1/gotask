package main

import (
	"math"
	"testing"
)

func absDiff(a, b float64) float64 { return math.Abs(a - b) }

// TestHeadline14Percent 冻结任务给出的锚点：条件缺失（立即归还 + 旧粗钳制、
// 无借调时序/租约）时，100 次实时尝试被打回 14 次 = 14.0%；
// 条件集合版（C_idle ∨ C_lease）在同一轨迹上打回 0 次。
func TestHeadline14Percent(t *testing.T) {
	rep := runIncident(canonicalConfig())
	im, co := rep.Immediate, rep.Conditional

	if len(rep.Trace) != 100 {
		t.Fatalf("轨迹应为 100 次尝试，实为 %d", len(rep.Trace))
	}
	if im.Attempts != 100 || co.Attempts != 100 {
		t.Fatalf("两版尝试数都应为 100：im=%d co=%d", im.Attempts, co.Attempts)
	}
	if im.RejectCount != 14 {
		t.Fatalf("条件缺失基线实时打回应为 14 次（一成四），实为 %d", im.RejectCount)
	}
	if got, want := im.RejectRatePct, 14.0; absDiff(got, want) > 1e-9 {
		t.Fatalf("打回占比应为 14.0%%，实为 %.6f%%", got)
	}
	if co.RejectCount != 0 {
		t.Fatalf("条件集合版应零打回，实为 %d：%+v", co.RejectCount, co.Rejects)
	}
	if co.RejectRatePct != 0 {
		t.Fatalf("条件集合版打回占比应为 0，实为 %.2f", co.RejectRatePct)
	}
}

// TestRejectAttribution 核对 14 次打回的逐次归属：恰好是 7 个突发簇
// 每簇 4 个同刻请求中溢出的 2 个，且打回瞬间实时组空闲均为 0。
func TestRejectAttribution(t *testing.T) {
	rep := runIncident(canonicalConfig())
	im := rep.Immediate

	wantTicks := []int{30, 30, 45, 45, 60, 60, 75, 75, 90, 90, 105, 105, 118, 118}
	if len(im.Rejects) != len(wantTicks) {
		t.Fatalf("打回明细数=%d，want %d", len(im.Rejects), len(wantTicks))
	}
	for i, e := range im.Rejects {
		if e.Tick != wantTicks[i] {
			t.Fatalf("第 %d 次打回 tick=%d，want %d", i, e.Tick, wantTicks[i])
		}
		if e.Kind != "burst" {
			t.Fatalf("tick=%d 打回应归属 burst，实为 %s", e.Tick, e.Kind)
		}
		if e.RTFree != 0 || e.RTUsed != 40 {
			t.Fatalf("打回瞬间应 rt.Used=40/free=0，实为 Used=%d free=%d", e.RTUsed, e.RTFree)
		}
	}
}

// TestReclaimTimingFacts 核对两版回收时序的关键事实：
// 基线 t=20 作业回调即触发旧 Reclaim，钳制后回收 0（残量 20 永久挂账）；
// 条件版等到 t=24 借入方 drain 完毕（C_idle）才全额回收 20。
func TestReclaimTimingFacts(t *testing.T) {
	rep := runIncident(canonicalConfig())
	im, co := rep.Immediate, rep.Conditional

	if im.ReclaimTick != 20 || im.ReclaimAmount != 0 {
		t.Fatalf("基线应 t=20 触发且被钳制回收 0：tick=%d amount=%d", im.ReclaimTick, im.ReclaimAmount)
	}
	if im.LoanLeak != 20 {
		t.Fatalf("基线借调残量（外流）应为 20，实为 %d", im.LoanLeak)
	}
	if co.ReclaimTick != 24 || co.ReclaimAmount != 20 || co.ReclaimReason != "borrower_idle" || co.Forced {
		t.Fatalf("条件版应 t=24 按 borrower_idle 全额回收 20：%+v", co)
	}
	if co.LoanLeak != 0 {
		t.Fatalf("条件版回收后残量应为 0，实为 %d", co.LoanLeak)
	}
	if co.RTUsedEnd != 22 { // 18 长驻 + t118 突发中准入的 4 个仍在服务（svc=10 跨期末）
		t.Fatalf("条件版期末 rt.Used 应为 22，实为 %d", co.RTUsedEnd)
	}
	if im.RTUsedEnd != 40 { // 18 长驻 + 20 残量 + 末次突发准入 2
		t.Fatalf("基线期末 rt.Used 应为 40，实为 %d", im.RTUsedEnd)
	}
}

// TestStuckBorrowerLeaseForce 核对题目硬性要求：借入方卡死时租约到期必须强制回收，
// 否则额度永久外流。条件版 t=30 强收、借调外流 0、期末实时台账回到长驻基线；
// 无租约基线外流 20 且实时打回更多。
func TestStuckBorrowerLeaseForce(t *testing.T) {
	s := runStuck(canonicalConfig())
	if s.ForceTick != 30 {
		t.Fatalf("强制回收应发生在租约到期 t=30，实为 t=%d", s.ForceTick)
	}
	if s.ConditionalLeak != 0 {
		t.Fatalf("租约强收后借调外流应为 0，实为 %d", s.ConditionalLeak)
	}
	if s.ConditionalRTUsedEnd != 18 {
		t.Fatalf("强收且短时任务释放后 rt.Used 应回到 RTBase=18，实为 %d", s.ConditionalRTUsedEnd)
	}
	if s.NaiveLeak != 20 {
		t.Fatalf("无租约卡死基线应保留 20 全额外流，实为 %d", s.NaiveLeak)
	}
	if s.NaiveRTUsedEnd != 38 {
		t.Fatalf("无租约基线期末 rt.Used 应为 18+20=38，实为 %d", s.NaiveRTUsedEnd)
	}
	if !(s.ConditionalRejects < s.NaiveRejects) {
		t.Fatalf("租约强收应减少实时打回：conditional=%d naive=%d",
			s.ConditionalRejects, s.NaiveRejects)
	}
}

// TestSweepDominance 在敏感性网格上核对：每个变体中条件集合版打回数不高于基线。
func TestSweepDominance(t *testing.T) {
	for _, r := range runSweep() {
		if r.Conditional > r.Immediate {
			t.Fatalf("变体 %s：条件版打回 %d 高于基线 %d", r.Name, r.Conditional, r.Immediate)
		}
	}
}
