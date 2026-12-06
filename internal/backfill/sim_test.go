package backfill

import (
	"math"
	"testing"
)

func TestDesignMissedSevenRounds(t *testing.T) {
	c := DefaultRangeConfig()
	if got := c.DesignMissed(); got != 7 {
		t.Fatalf("6h/50min 标定应错过 7 轮，实为 %d", got)
	}
}

func TestBoundsCanonical(t *testing.T) {
	c := DefaultRangeConfig()
	lo, hi, err := c.Bounds()
	if err != nil {
		t.Fatal(err)
	}
	if lo != 5 || hi != 8 {
		t.Fatalf("标定区间应为 [5,8]，实为 [%d,%d]", lo, hi)
	}
	rec, err := c.Recommend()
	if err != nil || rec != 6 {
		t.Fatalf("推荐值应为 6，实为 %d err=%v", rec, err)
	}
	for _, v := range []int{5, 6, 7, 8} {
		if !c.InRange(v) {
			t.Fatalf("上限 %d 应在区间内", v)
		}
	}
	for _, v := range []int{4, 9, 0} {
		if c.InRange(v) {
			t.Fatalf("上限 %d 不应在区间内", v)
		}
	}
}

func TestBoundsEmptyWhenIntegrityTooStrict(t *testing.T) {
	c := DefaultRangeConfig()
	c.MissingBudget = 10 // 下限被压到 1 轮，与压力上限仍相交
	lo, hi, err := c.Bounds()
	if err != nil {
		t.Fatal(err)
	}
	if lo != 1 || hi != 8 {
		t.Fatalf("放宽完整性后区间应为 [1,8]，实为 [%d,%d]", lo, hi)
	}
}

func TestBoundsEmptyWhenDownstreamTooTight(t *testing.T) {
	c := DefaultRangeConfig()
	c.PeakBudgetSec = 10 * 60 // 连一波 13m20s 都装不下
	if _, _, err := c.Bounds(); err == nil {
		t.Fatal("下游预算低于单轮服务时长时区间应为空")
	}
}

func TestBoundsWiderBudgetWidensRange(t *testing.T) {
	c := DefaultRangeConfig()
	c.SaturationBudget = 3
	lo, hi, err := c.Bounds()
	if err != nil {
		t.Fatal(err)
	}
	if lo != 5 || hi != 9 {
		t.Fatalf("放宽打满次数后区间上限应抬到峰值约束的 9，实为 [%d,%d]", lo, hi)
	}
}

func TestAblationThreeTimesBacklog(t *testing.T) {
	rows := Ablation()
	if len(rows) != 2 {
		t.Fatalf("应有全量补齐与只补最后一轮两行：%d", len(rows))
	}
	full, last := rows[0], rows[1]
	if full.PeakSec != 40*60 {
		t.Fatalf("全量补齐峰值应为 40 分钟，实为 %d 秒", full.PeakSec)
	}
	if last.PeakSec != 13*60+20 {
		t.Fatalf("只补最后一轮峰值应为 13m20s，实为 %d 秒", last.PeakSec)
	}
	if full.Saturated != 2 {
		t.Fatalf("全量补齐应打满下游 2 次，实为 %d", full.Saturated)
	}
	if full.Missing != 0 || last.Missing != 6 {
		t.Fatalf("全量补齐不应有缺口，只补最后一轮应缺 6 轮：%d %d", full.Missing, last.Missing)
	}
	if got := BacklogRatio(); math.Abs(got-3) > 1e-9 {
		t.Fatalf("堆积时长应差三倍，实为 %v", got)
	}
}

func TestEvaluateCapPerBusinessDay(t *testing.T) {
	c := DefaultRangeConfig()
	sc := []Scenario{{Name: "停机24小时", OutageSec: 24 * 3600}}
	res, err := Evaluate(c, sc, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 1 || res.Rows[0].Days != 2 {
		t.Fatalf("24 小时停机应涉及 2 个业务日：%+v", res.Rows)
	}
	if res.Backfilled != 10 {
		t.Fatalf("上限 5 时两日应各补 5 轮、共 10，实为 %d", res.Backfilled)
	}
	if res.Missed != 28 {
		t.Fatalf("24 小时应错过 28 轮，实为 %d", res.Missed)
	}
	if res.WorstPeakSec != 2*RoundServiceSec {
		t.Fatalf("上限 5 单日峰值应为 2 波 26m40s，实为 %d", res.WorstPeakSec)
	}
}

func TestEndpointsTradeOff(t *testing.T) {
	c := DefaultRangeConfig()
	ep, err := Endpoints(c, CanonicalScenarios())
	if err != nil {
		t.Fatal(err)
	}
	if ep.Lo.Cap != 5 || ep.Hi.Cap != 8 {
		t.Fatalf("两端应为 5/8：%+v", ep)
	}
	// 下限端：缺口更多、堆积更轻；上限端：缺口更少、堆积更重。
	if ep.Lo.Missing <= ep.Hi.Missing {
		t.Fatalf("下限端缺口应多于上限端：%d vs %d", ep.Lo.Missing, ep.Hi.Missing)
	}
	if ep.Lo.Completeness >= ep.Hi.Completeness {
		t.Fatalf("下限端完整度应低于上限端：%v vs %v", ep.Lo.Completeness, ep.Hi.Completeness)
	}
	if ep.Lo.PeakSec > ep.Hi.PeakSec {
		t.Fatalf("下限端峰值应不高于上限端：%d vs %d", ep.Lo.PeakSec, ep.Hi.PeakSec)
	}
	if ep.Hi.PeakSec > PeakBudgetSec {
		t.Fatalf("上限端峰值 %d 超过预算 %d", ep.Hi.PeakSec, PeakBudgetSec)
	}
	if ep.Hi.Saturated > SaturationBudget {
		t.Fatalf("上限端打满次数 %d 超过预算 %d", ep.Hi.Saturated, SaturationBudget)
	}
	// 设计停机（6 小时/7 轮）两端：下限端补 5 缺 2，上限端补满 7 缺 0。
	if ep.Lo.DesignMissing != 2 || ep.Hi.DesignMissing != 0 {
		t.Fatalf("设计停机缺口应为 2/0，实为 %d/%d", ep.Lo.DesignMissing, ep.Hi.DesignMissing)
	}
}

func TestMeasureBatchMonotone(t *testing.T) {
	prev := MeasureBatch(0, 0)
	for k := 1; k <= 30; k++ {
		m := MeasureBatch(k, 0)
		if m.PeakSec < prev.PeakSec || m.Waves < prev.Waves {
			t.Fatalf("峰值/波数应随补跑轮次单调不减：k=%d %+v", k, m)
		}
		prev = m
	}
}
