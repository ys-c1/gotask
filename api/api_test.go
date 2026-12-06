package api

import (
	"errors"
	"testing"
)

func TestTopoAndCycle(t *testing.T) {
	g := NewGraph()
	_ = g.Add(Step{Name: "a", Fn: func() error { return nil }})
	_ = g.Add(Step{Name: "b", Deps: []string{"a"}, Fn: func() error { return nil }})
	order, err := g.Topo()
	if err != nil || len(order) != 2 || order[0] != "a" {
		t.Fatalf("拓扑序不对：%v %v", order, err)
	}
	_ = g.Add(Step{Name: "c", Deps: []string{"b"}, Fn: func() error { return nil }})
	// 造环：a 依赖 c
	g2 := NewGraph()
	_ = g2.Add(Step{Name: "x", Deps: []string{"y"}, Fn: func() error { return nil }})
	_ = g2.Add(Step{Name: "y", Deps: []string{"x"}, Fn: func() error { return nil }})
	if _, err := g2.Topo(); err == nil {
		t.Fatal("应检测到环")
	}
}

func TestCatchUp(t *testing.T) {
	if got := PlanCatchUp(Plan{Every: 60, Catch: true, MaxRun: 3}, 0, 600); got != 3 {
		t.Fatalf("应补齐 3 轮，实为 %d", got)
	}
	if got := PlanCatchUp(Plan{Every: 60, Catch: false}, 0, 600); got != 1 {
		t.Fatalf("不补跑应只跑 1 轮，实为 %d", got)
	}
}

func TestRetryBudget(t *testing.T) {
	b := NewBudget(Options{Budget: 2})
	ok := func(error) bool { return true }
	if !ShouldRetry(errors.New("x"), ok, b) {
		t.Fatal("应可重试")
	}
	_ = b.Take()
	_ = b.Take()
	if ShouldRetry(errors.New("x"), ok, b) {
		t.Fatal("预算耗尽不应再试")
	}
}

func TestGateTimeout(t *testing.T) {
	m, err := NewGate(Gate{Name: "rel", Timeout: 30})
	if err != nil {
		t.Fatal(err)
	}
	if m.Tick(10) != "pending" {
		t.Fatal("应仍待决")
	}
	if m.Tick(50) != "expired" {
		t.Fatal("应过期")
	}
}

func TestBackfillSplitByBusinessDay(t *testing.T) {
	// 04:00 停 24 小时，周期 50 分钟，上限 5 轮/业务日。
	bs, err := SplitBackfill(Plan{Every: 50 * 60, Catch: true, MaxRun: 5}, 4*3600, 4*3600+24*3600, 0, 86400)
	if err != nil {
		t.Fatal(err)
	}
	if len(bs) != 2 {
		t.Fatalf("跨日停机应拆成 2 个业务日批次，实为 %d", len(bs))
	}
	if bs[0].DayKey == bs[1].DayKey {
		t.Fatalf("两个批次不应合并到同一业务日：%s", bs[0].DayKey)
	}
	if bs[0].Missed != 23 || bs[1].Missed != 5 {
		t.Fatalf("按业务日应为 23+5 轮，实为 %d+%d", bs[0].Missed, bs[1].Missed)
	}
	// 上限按业务日分别生效。
	if bs[0].Backfill != 5 || bs[0].Skipped != 18 {
		t.Fatalf("首日上限 5 应补 5 缺 18：%+v", bs[0])
	}
}

func TestBackfillRangeAndLedger(t *testing.T) {
	lo, hi, rec, err := BackfillBounds(DefaultBackfillRange())
	if err != nil {
		t.Fatal(err)
	}
	if lo != 5 || hi != 8 || rec != 6 {
		t.Fatalf("标定区间/推荐应为 [5,8] / 6，实为 [%d,%d] / %d", lo, hi, rec)
	}
	bs, err := SplitBackfill(Plan{Every: 50 * 60, Catch: true, MaxRun: rec}, 4*3600, 4*3600+6*3600, 0, 86400)
	if err != nil {
		t.Fatal(err)
	}
	l := NewBackfillLedger()
	for _, b := range bs {
		if err := RecordBackfill(l, NewBackfillEntry(b)); err != nil {
			t.Fatal(err)
		}
	}
	r := ReconcileBackfill(bs, l)
	if !r.OK {
		t.Fatalf("如约落账应自洽：%+v", r)
	}
	if r.Totals.Missed != 7 || r.Totals.Backfilled != 6 || r.Totals.Skipped != 1 || r.Short != 1 {
		t.Fatalf("6 小时停机上限 6 应记 7/6/1、缺口 1，实为 %+v short=%d", r.Totals, r.Short)
	}
}
