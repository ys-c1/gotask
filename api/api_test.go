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

func TestReadinessEndToEnd(t *testing.T) {
	// 条件判定：漂移上游 + 空读算零 => 必须检查
	verdict, reasons := MustCheck(TaskSpec{
		Name:       "daily-sum",
		ReadsInput: true,
		AllUpstream: []Source{
			{Name: "orders", Jitter: true, HasReadyAPI: true},
		},
	})
	if verdict != "required" || len(reasons) == 0 {
		t.Fatalf("应判定必须检查：%s %v", verdict, reasons)
	}

	// 两版对比：同一份场景，时间版空读 23%，就绪版零空读
	cfg := BuildConfig{
		Rounds: 100, Every: 3600, LateFraction: 0.21, MissingFraction: 0.02,
		TimeoutTicks: 20, MaxLateTicks: 19, Seed: 42, Sources: []string{"orders"},
	}
	rounds, _ := BuildRounds(cfg)
	c := CompareVersions(rounds, cfg.Sources, cfg.Every, cfg.TimeoutTicks)
	if c.TimeOnly.Empty != 23 || c.Gated.Empty != 0 || c.Gated.Alerts != 2 {
		t.Fatalf("核对不符：timeEmpty=%d gatedEmpty=%d alerts=%d",
			c.TimeOnly.Empty, c.Gated.Empty, c.Gated.Alerts)
	}

	// 幂等信号 + 就绪表：重投不重复触发，查表到齐才放行
	log := NewReadyLog()
	sig := ReadySignal{ID: "b1/orders", Source: "orders", Batch: "b1", IssuedAt: 10}
	if dup, _ := log.Receive(sig); dup {
		t.Fatal("首投不应重复")
	}
	if dup, _ := log.Receive(sig); !dup {
		t.Fatal("重投应幂等")
	}
	tbl := NewReadyTable()
	if _, ok := tbl.AllReady([]string{"orders"}, "b1"); ok {
		t.Fatal("未登记不应就绪")
	}
	tbl.Mark("orders", "b1")
	if _, ok := tbl.AllReady([]string{"orders"}, "b1"); !ok {
		t.Fatal("登记后应就绪")
	}
}
