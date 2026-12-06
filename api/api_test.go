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

func TestWaitRequiresTimeoutAndPersistsCallbackID(t *testing.T) {
	store := NewMemWaitStore()
	w, err := OpenWaits(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Begin("t1", "charge", "cb-1", 0, 100); err == nil {
		t.Fatal("无超时的等待应被拒绝")
	}
	if _, err := w.Begin("t1", "charge", "cb-1", 30, 100); err != nil {
		t.Fatal(err)
	}

	// 重启：只从存储恢复，仍应记得在等 cb-1。
	w2, err := OpenWaits(store)
	if err != nil {
		t.Fatal(err)
	}
	if got := w2.Pending(); len(got) != 1 || got[0].CallbackID != "cb-1" {
		t.Fatalf("重启后未恢复到原回调：%+v", got)
	}
	if woke, _ := w2.Callback("t1", "charge", "cb-2", 110); woke {
		t.Fatal("不匹配的回调必须忽略")
	}
	if woke, _ := w2.Callback("t1", "charge", "cb-1", 111); !woke {
		t.Fatal("匹配的回调应唤醒")
	}
}
