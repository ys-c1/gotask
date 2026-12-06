package chain

import (
	"fmt"
	"math"
	"math/rand"
	"strings"
	"testing"
)

func equalDurs(n int, d float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = d
	}
	return out
}

// TestIncidentAnchor40Percent 锁定事故口径的解析锚点：
// N=20、每层 1μ、整链预算 B=12μ → 恰好完成 12 层，尾部 8 层未执行 = 40%。
func TestIncidentAnchor40Percent(t *testing.T) {
	r := RunWholeChain(equalDurs(20, 1), 12, 0.4)
	if r.Completed != 12 {
		t.Fatalf("应完成 12 层，实为 %d", r.Completed)
	}
	if got := r.UnexecutedShare(); math.Abs(got-0.4) > 1e-12 {
		t.Fatalf("未执行占比应为 0.40，实为 %.4f", got)
	}
	if r.TailLen != 8 || r.TailExecuted != 0 || r.TailRate() != 0 {
		t.Fatalf("事故尾部应为 8 层且执行率 0：tailLen=%d executed=%d rate=%.2f", r.TailLen, r.TailExecuted, r.TailRate())
	}
	if r.NotStartedAt != 13 {
		t.Fatalf("第 13 层应未启动，NotStartedAt=%d", r.NotStartedAt)
	}
	if r.TimedOutLayer != 0 {
		t.Fatalf("等时长边界上不应有层被杀在预算中途，TimedOutLayer=%d", r.TimedOutLayer)
	}
	if math.Abs(r.Elapsed-12) > 1e-12 || r.ChainOK {
		t.Fatalf("耗时应为 12 且链未完成：elapsed=%v ok=%v", r.Elapsed, r.ChainOK)
	}
}

// TestWholeChainTailStarvationProof 验证结构性结论：
// B=12μ 固定时，任何 N>12 的链，第 13 层及以后都不可能完成，
// 未执行占比 = (N-12)/N 随深度单调扩大。
func TestWholeChainTailStarvationProof(t *testing.T) {
	cases := []struct {
		n         int
		unexec    float64
		firstTail int // 0-based：第一个不应完成的下标（第 13 层）
	}{
		{16, 0.25, 12},
		{20, 0.40, 12},
		{24, 0.50, 12},
		{30, 0.60, 12},
		{40, 0.70, 12},
	}
	for _, tc := range cases {
		r := RunWholeChain(equalDurs(tc.n, 1), 12, 0.4)
		if r.Completed != 12 {
			t.Fatalf("N=%d 预算内只应完成 12 层，实为 %d", tc.n, r.Completed)
		}
		if math.Abs(r.UnexecutedShare()-tc.unexec) > 1e-12 {
			t.Fatalf("N=%d 未执行占比应为 %.2f，实为 %.4f", tc.n, tc.unexec, r.UnexecutedShare())
		}
		for _, idx := range r.CompletedIdx {
			if idx >= tc.firstTail {
				t.Fatalf("N=%d 第 %d 层（0-based %d）不应在整链预算内完成", tc.n, idx+1, idx)
			}
		}
	}
}

// TestPerLayerGivesEveryLayerASlice 验证分层策略下每层都有独立超时切片：
// 只要层时长不超过 τ，任意深度都能全成，不存在累计饥饿。
func TestPerLayerGivesEveryLayerASlice(t *testing.T) {
	for _, n := range []int{20, 40, 100} {
		r := RunPerLayer(equalDurs(n, 1), 2, 0.4)
		if !r.ChainOK || r.Completed != n {
			t.Fatalf("N=%d τ=2 应全部完成：completed=%d ok=%v", n, r.Completed, r.ChainOK)
		}
		if math.Abs(r.Elapsed-float64(n)) > 1e-9 {
			t.Fatalf("N=%d 耗时应为 %d，实为 %v", n, n, r.Elapsed)
		}
	}
	// 持续慢层：第一层即触发层超时并消耗 τ，fail-stop。
	r := RunPerLayer([]float64{5, 1, 1}, 3, 0.4)
	if r.TimedOutLayer != 1 || r.Completed != 0 || math.Abs(r.Elapsed-3) > 1e-9 {
		t.Fatalf("慢层场景不符：%+v", r)
	}
}

// TestSegmentedArchitectureAtCap 验证目标架构在选定上限 L*=20 下
// 尾部执行率与成链率都达到 99% 目标，且 4 个段全部提交。
func TestSegmentedArchitectureAtCap(t *testing.T) {
	rng := rand.New(rand.NewSource(20261207))
	sr := RunSegmented(20, 5, 4.605, 0.2, 0.4, 3, ExpDist, rng, false)
	if sr.Segments != 4 || sr.CommittedSegs != 4 || !sr.ChainOK {
		t.Fatalf("20 层应切 4 段并全部提交：%+v", sr)
	}
	if sr.TailRate() < 0.99 {
		t.Fatalf("推荐架构 N=20 尾部执行率应 ≥99%%，实为 %.3f", sr.TailRate())
	}
}

// TestSegmentedPersistentSlowLayerStopsAtSegment 验证持续慢层在段级耗尽尝试后
// 停在失败段、检查点停在上一段（生产 Resume 的仿真对应物）。
func TestSegmentedPersistentSlowLayerStopsAtSegment(t *testing.T) {
	alwaysSlow := func(_ *rand.Rand, _ float64) float64 { return 10 }
	sr := RunSegmented(20, 5, 3, 0, 0.4, 2, alwaysSlow, rand.New(rand.NewSource(1)), true)
	if sr.ChainOK {
		t.Fatal("持续超时长层不应让链成功")
	}
	if sr.FailedSegment != 1 || sr.CommittedSegs != 0 {
		t.Fatalf("应停在第 1 段、已提交 0 段：failed=%d committed=%d", sr.FailedSegment, sr.CommittedSegs)
	}
	if sr.Attempts != 2 {
		t.Fatalf("第 1 段应尝试 2 次，总尝试=%d", sr.Attempts)
	}
}

// TestStudyNumbersAndReport 跑完整研究，锁定关键结论与报告内容。
func TestStudyNumbersAndReport(t *testing.T) {
	s := RunStudy(DefaultParams())

	if math.Abs(s.Anchor.UnexecutedShare()-0.4) > 1e-12 {
		t.Fatalf("锚点 40%% 漂移：%.4f", s.Anchor.UnexecutedShare())
	}
	// 固定种子 MC 复现事故：平均未执行占比落在 40% 附近。
	if s.IncidentW.UnexecShare < 0.37 || s.IncidentW.UnexecShare > 0.43 {
		t.Fatalf("MC 事故未执行占比异常：%.3f", s.IncidentW.UnexecShare)
	}
	if s.IncidentW.MeanCompleted < 11.5 || s.IncidentW.MeanCompleted > 12.5 {
		t.Fatalf("MC 平均完成层数异常：%.2f", s.IncidentW.MeanCompleted)
	}

	// 深度对比主表：W 的未执行占比随 N 单调不减，且 N=20 与锚点一致。
	var prev float64 = -1
	for _, r := range s.Rows {
		if r.W.UnexecShare < prev-0.02 { // MC 容差
			t.Fatalf("W 未执行占比应随深度上升：N=%d %.3f < prev %.3f", r.N, r.W.UnexecShare, prev)
		}
		prev = r.W.UnexecShare
	}

	// 取 L*=20 的核对行：推荐分段架构达标，尾率差值巨大。
	var v20 *VerifyRow
	for i := range s.Verify {
		if s.Verify[i].N == 20 {
			v20 = &s.Verify[i]
		}
	}
	if v20 == nil {
		t.Fatal("缺少 N=20 核对行")
	}
	if v20.S.TailRate < 0.99 || v20.S.ChainOK < 0.99 {
		t.Fatalf("L*=20 新版应达 99%% 目标：tail=%.4f ok=%.4f", v20.S.TailRate, v20.S.ChainOK)
	}
	if v20.TailDeltaPP < 70 {
		t.Fatalf("L*=20 尾率差值应 ≥70pp，实为 %.1f", v20.TailDeltaPP)
	}
	if v20.TimeDelta <= 0 {
		t.Fatalf("新版交付 20 层的均耗应高于被杀死的 W：Δ=%.2f", v20.TimeDelta)
	}

	// 场景核算：少重试（2 试）的可靠性解析上限恰为 20，与选定 L* 咬合。
	if len(s.Scenarios) != 5 {
		t.Fatalf("应有 5 个场景，实为 %d", len(s.Scenarios))
	}
	if got := s.Scenarios[3].CapRec; got != 20 {
		t.Fatalf("少重试场景建议上限应为 20（可靠性约束），实为 %d", got)
	}
	if s.RangeLo > 20 || s.RangeHi < 20 {
		t.Fatalf("建议区间跨度应包含 20：[%d,%d]", s.RangeLo, s.RangeHi)
	}

	md := RenderMarkdown(s)
	for _, want := range []string{
		"**40.0%**",
		"L13–L20",
		"结构性证明",
		"20–24 层",
		"PlanSegments",
		"chainsim",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("报告缺少关键内容 %q", want)
		}
	}
	// 报告中的尾率差必须与核对行一致。
	deltaText := fmt.Sprintf("+%.1f 个百分点", v20.TailDeltaPP)
	if !strings.Contains(md, deltaText) {
		t.Errorf("报告应包含与核对行一致的尾率差 %q", deltaText)
	}
}

// TestReliabilityCapFormula 校验解析可靠性上限的基本性质。
func TestReliabilityCapFormula(t *testing.T) {
	// q=0.99、s=5、A=3：单段提交概率极高，上限远超 40。
	if got := reliabilityCap(0.99, 5, 3, 0.99); got < 100 {
		t.Fatalf("p99+3试 可靠性上限应很大，实为 %d", got)
	}
	// q=0.9502（τ=3μ 指数 p95）、s=5、A=1：单段成功率 q^5≈0.774，连一段都难达 99%。
	if got := reliabilityCap(1-math.Exp(-3), 5, 1, 0.99); got != 0 {
		t.Fatalf("单次尝试下 5 层段不应满足 99%% 成链，got=%d", got)
	}
	// survivalQ 分位单调。
	if q95 := survivalQ("exp", 3); math.Abs(q95-0.9502129) > 1e-4 {
		t.Fatalf("指数 τ=3μ 分位异常：%.5f", q95)
	}
	if qn := survivalQ("lognorm", 5); qn < 0.98 || qn > 0.995 {
		t.Fatalf("对数正态 τ=5μ 分位应≈p99，实为 %.4f", qn)
	}
}
