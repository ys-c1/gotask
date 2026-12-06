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

func TestMergePartial(t *testing.T) {
	bs := []BranchResult{
		{Name: "a", State: BranchSucceeded, Seq: 0},
		{Name: "b", State: BranchSucceeded, Seq: 1},
		{Name: "c", State: BranchFailed, Seq: 2},
	}
	o, err := MergeBranches(MergeExplicitPartial, bs)
	if err != nil {
		t.Fatal(err)
	}
	if o.Status != MergePartial {
		t.Fatalf("两成一败应显式判为 partial，实为 %s", o.Status)
	}
	if len(o.Failed) != 1 || o.Failed[0] != "c" || len(o.Retry) != 1 || o.Retry[0] != "c" {
		t.Fatalf("应保留并重跑失败分支 c：失败 %v 重跑 %v", o.Failed, o.Retry)
	}
}
