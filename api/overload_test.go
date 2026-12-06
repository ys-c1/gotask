package api

import "testing"

// TestOverloadFacadeComparison 走 api 对外门面跑事故语料两版对照，
// 保证外部调用方（以及平台验证脚本）通过 gotask/api 就能拿到结论。
func TestOverloadFacadeComparison(t *testing.T) {
	sc := IncidentScenario()
	base, bp, err := CompareOverload(sc, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if base.Drops != 5000 || base.MisDrops != 1300 || base.MisShare < 0.2599 || base.MisShare > 0.2601 {
		t.Fatalf("门面基线数字不对: drops=%d mis=%d share=%v", base.Drops, base.MisDrops, base.MisShare)
	}
	if bp.Drops != 1250 || bp.MisDrops != 0 {
		t.Fatalf("门面新版数字不对: drops=%d mis=%d", bp.Drops, bp.MisDrops)
	}
	ep, err := CheckThresholdEndpoints(sc, DefaultOverloadConfig().SoftTicks, DefaultOverloadConfig().HardTicks)
	if err != nil {
		t.Fatal(err)
	}
	if ep.DeltaMisDrops != 750 || ep.DeltaBlockSum != 280890 {
		t.Fatalf("门面端点差值不对: %+v", ep)
	}
	pts, err := SweepOverloadHard(sc, 40, []int{60, 140, 260})
	if err != nil || len(pts) != 3 {
		t.Fatalf("门面扫描失败: pts=%v err=%v", pts, err)
	}
	if pts[1].MisDrops != 0 {
		t.Fatalf("膝点 H=140 误丢应为 0: %+v", pts[1])
	}
}
