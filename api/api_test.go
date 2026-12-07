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

func TestZombieAuditFacade(t *testing.T) {
	rep := RunZombieAudit()
	if rep.Total != 100 || rep.Zombies != 13 {
		t.Fatalf("语料应为 100 条/13 僵尸，实为 %d/%d", rep.Total, rep.Zombies)
	}
	got := map[string]ZombieConfusion{}
	for _, c := range rep.Runs {
		got[c.Key] = c
	}
	// 落地方案：双信号 + 连续确认，误杀与漏判都应为 0。
	dc := got["dual-confirmed"]
	if dc.FP != 0 || dc.FN != 0 || dc.TP != 13 {
		t.Fatalf("双信号确认版应为 FP=0 FN=0 TP=13，实为 %+v", dc)
	}
	// 单心跳公平对照：9 个心跳照发的假死任务漏判。
	sc := got["single-confirmed"]
	if sc.FP != 0 || sc.FN != 9 {
		t.Fatalf("单心跳确认版应为 FP=0 FN=9，实为 %+v", sc)
	}
	// 门面可建内存队列扫描器并完成一次自动重派。
	r, err := NewZombieRegistry(NewZombieMemStore(), DefaultZombiePolicy(), ZombieModeDualSignal, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Enqueue("api-job", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Dispatch("api-job", "w", 0); err != nil {
		t.Fatal(err)
	}
	for now := 10; now <= 100; now += 10 {
		_ = r.Heartbeat("api-job", now)
	}
	_ = r.ReportProgress("api-job", 20, 1)
	if _, _, err := r.Scan(120); err != nil { // 首轮 suspect
		t.Fatal(err)
	}
	_, st, err := r.Scan(130) // 二轮确认 -> 自动重派
	if err != nil || st.Reassigned != 1 {
		t.Fatalf("门面扫描应自动重派: st=%+v err=%v", st, err)
	}
}
