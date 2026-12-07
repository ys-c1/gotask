package replay

import (
	"testing"

	"gotask/internal/model"
)

// 批次内的 6 个写步骤：4 扫表/资金可重入，1 资金补偿不可重入，1 纯读。
func demoSteps() []model.Step {
	noop := func() error { return nil }
	return []model.Step{
		{Name: "backfill.chunk", Class: model.ClassScan, Reentrant: model.Reentrant, Fn: noop},
		{Name: "event.dedup", Class: model.ClassScan, Reentrant: model.Reentrant, Fn: noop},
		{Name: "quota.borrow", Class: model.ClassFund, Reentrant: model.Reentrant, Fn: noop},
		{Name: "quota.reclaim", Class: model.ClassFund, Reentrant: model.Reentrant, Fn: noop},
		{Name: "dag.compensate", Class: model.ClassFund, Reentrant: model.NonReentrant, Fn: noop},
		{Name: "schedule.catchup", Class: model.ClassPure, Reentrant: model.Reentrant, Fn: noop},
	}
}

func TestAssertDeclared(t *testing.T) {
	p := NewPlanner()
	declared := demoSteps()
	if err := p.AssertDeclared(declared); err != nil {
		t.Fatalf("已声明步骤应通过：%v", err)
	}
	undeclared := append(demoSteps(), model.Step{Name: "mystery", Class: model.ClassScan})
	if err := p.AssertDeclared(undeclared); err == nil {
		t.Fatal("未声明可重入性的步骤应被拒绝")
	}
	badClass := append(demoSteps(), model.Step{Name: "x", Class: "weird", Reentrant: model.Reentrant})
	if err := p.AssertDeclared(badClass); err == nil {
		t.Fatal("无重放策略的类别应报错")
	}
}

func TestRouteByMark(t *testing.T) {
	p := NewPlanner()
	re := model.Step{Name: "quota.borrow", Class: model.ClassFund, Reentrant: model.Reentrant}
	non := model.Step{Name: "dag.compensate", Class: model.ClassFund, Reentrant: model.NonReentrant}

	// 可重入带键：成功/不明都允许重放，由键折叠
	if r, _ := p.Route(re, StateSucceeded, "k1"); r != RouteReplay {
		t.Fatalf("可重入带键应重放，实为 %v", r)
	}
	// 资金类无键：禁止裸放，转死信
	if r, _ := p.Route(re, StateAttempted, ""); r != RouteDeadLetter {
		t.Fatalf("资金类无键应转死信，实为 %v", r)
	}
	// 不可重入：已成功跳过，状态不明死信，未启动才执行
	if r, _ := p.Route(non, StateSucceeded, "k"); r != RouteSkip {
		t.Fatalf("不可重入且已成功应跳过，实为 %v", r)
	}
	if r, _ := p.Route(non, StateAttempted, "k"); r != RouteDeadLetter {
		t.Fatalf("不可重入且状态不明应死信，实为 %v", r)
	}
	if r, _ := p.Route(non, StateNotStarted, "k"); r != RouteReplay {
		t.Fatalf("不可重入但未启动应允许执行，实为 %v", r)
	}
	// 未声明步骤一律死信
	unknown := model.Step{Name: "u", Class: model.ClassScan}
	if _, err := p.Route(unknown, StateSucceeded, "k"); err == nil {
		t.Fatal("未声明步骤重放应报错")
	}
}

func TestBatchOverrideAndClassIsolation(t *testing.T) {
	p := NewPlanner()
	s := model.Step{Name: "backfill.chunk", Class: model.ClassScan, Reentrant: model.Reentrant}

	// 步骤级批次覆盖
	if err := p.MarkStep(s.Name, model.NonReentrant); err != nil {
		t.Fatal(err)
	}
	if p.Effective(s) != model.NonReentrant {
		t.Fatal("步骤级批次覆盖应生效")
	}
	// 同类别的另一步骤不受影响
	other := model.Step{Name: "event.dedup", Class: model.ClassScan, Reentrant: model.Reentrant}
	if p.Effective(other) != model.Reentrant {
		t.Fatal("步骤级覆盖不应波及同类其它步骤")
	}

	// 类别级批次覆盖：扫表类整体改为不可重入
	p2 := NewPlanner()
	if err := p2.MarkClass(model.ClassScan, model.NonReentrant); err != nil {
		t.Fatal(err)
	}
	if p2.Effective(s) != model.NonReentrant || p2.Effective(other) != model.NonReentrant {
		t.Fatal("类别级覆盖应作用于整类")
	}
	// 资金类策略不受扫表类覆盖影响——两套策略不能共用一套
	fund := model.Step{Name: "quota.borrow", Class: model.ClassFund, Reentrant: model.Reentrant}
	if p2.Effective(fund) != model.Reentrant {
		t.Fatal("扫表类覆盖不得串到资金类")
	}
	scanPol, _ := p2.Policy(model.ClassScan)
	fundPol, _ := p2.Policy(model.ClassFund)
	if scanPol.DefaultReentrant == fundPol.DefaultReentrant {
		t.Fatal("扫表类与资金类默认策略必须不同")
	}
	// 非法标记
	if err := p2.MarkClass(model.ClassFund, model.ReentrantUnknown); err == nil {
		t.Fatal("未声明标记不能作为覆盖值")
	}
}

func TestLedgerFoldAndDiff(t *testing.T) {
	l := NewLedger()
	l.BlindWrite("a") // 首写
	l.BlindWrite("a") // 无标记重复落库
	l.BlindWrite("a")
	if l.BlindDupes != 2 || l.Landed() != 1 {
		t.Fatalf("盲写重复计数不对：%+v", l)
	}
	l.KeyedWrite("b") // 首写
	if l.KeyedWrite("b") != true {
		t.Fatal("同键第二次有标记写入应被折叠")
	}
	if l.Blocked != 1 || l.Landed() != 2 {
		t.Fatalf("有标记折叠计数不对：%+v", l)
	}
	if l.Diff() != l.BlindDupes-l.Blocked {
		t.Fatal("差值应为盲写重复数减拦截数")
	}
}

func TestSimulateReplayScenario(t *testing.T) {
	p := NewPlanner()
	steps := demoSteps()
	// 9 个任务，第 4 个失败；失败任务 4 步成功、第 5 步状态不明；重试 3 次。
	res, err := p.Simulate(SimConfig{
		Tasks: 9, FailTask: 3, Retries: 3, WriteSteps: steps, FailAfter: 4,
	})
	if err != nil {
		t.Fatal(err)
	}

	// ---- 无标记版本：复现“两成二”重复写入 ----
	// 总写入尝试 = 8 成功任务*6 + 失败任务触达 5*(首次+3重试) = 48 + 20 = 68
	if res.Baseline.BlindAttempts != 68 {
		t.Fatalf("盲写尝试应为 68，实为 %d", res.Baseline.BlindAttempts)
	}
	// 重复 = 触达 5 步 * 重试 3 次 = 15
	if res.Baseline.BlindDupes != 15 {
		t.Fatalf("盲写重复应为 15，实为 %d", res.Baseline.BlindDupes)
	}
	if pct := int(res.Baseline.DupRatio()*100 + 0.5); pct != 22 {
		t.Fatalf("重复写入占比应四舍五入为 22%%，实为 %d%%", pct)
	}

	// ---- 有标记版本：重复落库清零，按标记分流 ----
	// 可重入的 4 个触达步骤（backfill/event/borrow/reclaim）各重试 3 次 = 12 次被折叠
	if res.Marked.Blocked != 12 {
		t.Fatalf("幂等键应折叠 12 次重复写，实为 %d", res.Marked.Blocked)
	}
	// 不可重入的 dag.compensate 状态不明，3 次重试全部转死信
	if res.DeadLetter != 3 {
		t.Fatalf("不可重入且状态不明应转死信 3 次，实为 %d", res.DeadLetter)
	}
	// 有标记版本零重复落库；与无标记版本的差值恰为 15
	if res.Marked.BlindDupes != 0 {
		t.Fatalf("有标记版本重复落库应为 0，实为 %d", res.Marked.BlindDupes)
	}
	if diff := res.Baseline.BlindDupes - res.Marked.BlindDupes; diff != 15 {
		t.Fatalf("标记前后重复写入条数差值应为 15，实为 %d", diff)
	}
	// 唯一落库条数两版一致（下游对账的正确口径）
	wantUnique := 8*6 + 5 // 成功任务 48 + 失败任务触达 5
	if res.Marked.Landed() != wantUnique {
		t.Fatalf("唯一落库应为 %d，实为 %d", wantUnique, res.Marked.Landed())
	}
}

func TestMustIdempotentSet(t *testing.T) {
	p := NewPlanner()
	got := p.MustIdempotentSteps(demoSteps())
	want := map[string]bool{
		"backfill.chunk": true, "event.dedup": true,
		"quota.borrow": true, "quota.reclaim": true,
	}
	if len(got) != len(want) {
		t.Fatalf("必须幂等步骤数不对：%v", got)
	}
	for _, name := range got {
		if !want[name] {
			t.Fatalf("步骤 %s 不应在必须幂等集合内", name)
		}
	}
	// 全局登记里必须幂等的条目均带理由
	for _, e := range MustIdempotent() {
		if e.Reason == "" || e.Reentrant != model.Reentrant {
			t.Fatalf("必须幂等登记不完整：%+v", e)
		}
	}
}
