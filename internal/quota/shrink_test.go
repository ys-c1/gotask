package quota

import (
	"errors"
	"testing"

	"gotask/internal/model"
)

func TestFreezeTicksFormula(t *testing.T) {
	cases := []struct {
		used, limit, rate, want int
	}{
		{80, 40, 2, 21}, // floor(40/2)+1：第 21 tick 才出现首个空闲槽
		{80, 40, 1, 41},
		{80, 40, 40, 2}, // 一 tick 释放 40：t=1 时 Used=40，仍无空闲；t=2 才 <40
		{80, 80, 2, 0},  // 已等于上限，不冻结
		{30, 40, 2, 0},  // 已低于目标
		{80, 40, 0, 0},  // 无速率不可算
	}
	for _, tc := range cases {
		if got := FreezeTicks(tc.used, tc.limit, tc.rate); got != tc.want {
			t.Fatalf("FreezeTicks(%d,%d,%d)=%d want %d", tc.used, tc.limit, tc.rate, got, tc.want)
		}
	}
}

func TestPlanBatchesCanonicalSplit(t *testing.T) {
	plan, err := PlanBatches(CanonicalFrom, CanonicalTo, DefaultBatchPolicy())
	if err != nil {
		t.Fatal(err)
	}
	want := []BatchStep{
		{Index: 1, From: 100, To: 80, Cut: 20},
		{Index: 2, From: 80, To: 60, Cut: 20},
		{Index: 3, From: 60, To: 40, Cut: 20},
	}
	if len(plan.Steps) != len(want) {
		t.Fatalf("批次数=%d， want %d：%+v", len(plan.Steps), len(want), plan.Steps)
	}
	for i, w := range want {
		got := plan.Steps[i]
		if got.From != w.From || got.To != w.To || got.Cut != w.Cut || got.Index != w.Index {
			t.Fatalf("第 %d 批 = %+v， want %+v", i+1, got, w)
		}
		if !DefaultBatchPolicy().CheckStep(got) {
			t.Fatalf("第 %d 批 %+v 应满足分批纪律", i+1, got)
		}
		if got.Ratio <= 0 || got.Ratio > 0.35+1e-9 {
			t.Fatalf("第 %d 批比例异常：%.4f", i+1, got.Ratio)
		}
	}
	// 一次性砍六成必须被分批纪律拒绝。
	bad := BatchStep{Index: 1, From: 100, To: 40, Cut: 60, Ratio: 0.6}
	if DefaultBatchPolicy().CheckStep(bad) {
		t.Fatal("一次性 100→40（砍 60%）不应通过分批纪律")
	}
}

func TestPlanBatchesRatioOnlyTerminates(t *testing.T) {
	plan, err := PlanBatches(100, 40, BatchPolicy{MaxCutRatio: 0.3})
	if err != nil {
		t.Fatal(err)
	}
	cur := 100
	for _, s := range plan.Steps {
		if s.From != cur {
			t.Fatalf("批次不连续：上批终点 %d 与本批起点 %d", cur, s.From)
		}
		if s.Ratio > 0.3+1e-9 {
			t.Fatalf("批次削减比例 %.3f 超过 0.3", s.Ratio)
		}
		cur = s.To
	}
	if cur != 40 {
		t.Fatalf("计划应收口到 40，实际 %d", cur)
	}
}

func TestPlanBatchesValidation(t *testing.T) {
	if _, err := PlanBatches(40, 100, DefaultBatchPolicy()); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("缩容方向反转应报参数错误，got %v", err)
	}
	if _, err := PlanBatches(100, 40, BatchPolicy{MaxCutRatio: 1.2}); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("比例越界应报错，got %v", err)
	}
}

// canonicalBadRequest 复现事故中的条件外缩容：
// 周一 10:30 高峰、硬缩一次性 100→40、在用 80、速率 2。
func canonicalBadRequest(t *testing.T) (map[string]*Group, ShrinkRequest, GuardPolicy) {
	t.Helper()
	groups := map[string]*Group{"biz": {Name: "biz", Limit: 100, Used: 80}}
	guard := DefaultGuard()
	tx := BeginTx(groups, "biz")
	req := ShrinkRequest{
		Group: "biz", From: 100, To: 40, Used: 80, Mode: ModeHard,
		At: Clock{Day: 1, Minute: 10*60 + 30}, // 周一 10:30 早高峰
		Tx: tx, DrainRate: CanonicalDrainRate,
	}
	return groups, req, guard
}

func TestConditionSetRejectsOutOfConditionsShrink(t *testing.T) {
	_, req, guard := canonicalBadRequest(t)
	ev := Evaluate(req, guard)
	if ev.OK {
		t.Fatal("条件外硬缩不应通过允许条件集合")
	}
	if ev.FreezeTicks != 21 {
		t.Fatalf("冻结时长应为 21 tick，实际 %d", ev.FreezeTicks)
	}
	got := map[ConditionCode]bool{}
	for _, r := range ev.Results {
		got[r.Code] = r.OK
	}
	// 目标合法与事务就绪两条满足；其余四条全部违反。
	if !got[CondTargetValid] {
		t.Error("目标值本身合法，target_valid 应通过")
	}
	if !got[CondRollback] {
		t.Error("已开启事务，rollback_ready 应通过")
	}
	for _, code := range []ConditionCode{CondDrainGrace, CondWindow, CondBatchLimit, CondFreezeBudget} {
		if got[code] {
			t.Errorf("条件 %s 在事故场景下应不通过", code)
		}
	}
	codes := stringsJoin(ev.Codes())
	if codes != "drain_grace,business_window,batch_limit,freeze_budget" {
		t.Fatalf("违反条件集合顺序不符：%s", codes)
	}
	// 条件目录恰好六条，且代码与评估覆盖一致。
	catalog := ConditionCatalog()
	if len(catalog) != 6 {
		t.Fatalf("允许条件集合应有 6 条，实际 %d", len(catalog))
	}
}

func TestConditionSetAcceptsGuardedBatches(t *testing.T) {
	plan, err := PlanBatches(CanonicalFrom, CanonicalTo, DefaultBatchPolicy())
	if err != nil {
		t.Fatal(err)
	}
	guard := DefaultGuard()
	night := Clock{Day: 2, Minute: 2*60 + 30} // 周二 02:30 夜间低峰窗
	// 第一批 100→80：在用 80 恰好等于新上限，软缩通道兜底。
	tx := BeginTx(map[string]*Group{"biz": {Name: "biz", Limit: 100, Used: 80}}, "biz")
	req := ShrinkRequest{
		Group: "biz", From: 100, To: 80, Used: 80, Mode: ModeSoft,
		At: night, Step: &plan.Steps[0], Tx: tx, DrainRate: CanonicalDrainRate,
	}
	ev := Evaluate(req, guard)
	if !ev.OK {
		for _, v := range ev.Violations() {
			t.Errorf("合规首批应通过，违反 %s：%s", v.Code, v.Detail)
		}
	}
	// 末批 60→40，假设在用已自然回落到 40。
	tx2 := BeginTx(map[string]*Group{"biz": {Name: "biz", Limit: 60, Used: 40}}, "biz")
	last := plan.Steps[2]
	req2 := ShrinkRequest{
		Group: "biz", From: 60, To: 40, Used: 40, Mode: ModeSoft,
		At: night, Step: &last, Tx: tx2, DrainRate: CanonicalDrainRate,
	}
	if ev2 := Evaluate(req2, guard); !ev2.OK {
		for _, v := range ev2.Violations() {
			t.Errorf("合规末批应通过，违反 %s：%s", v.Code, v.Detail)
		}
	}
}

func TestConditionSetRequiresTx(t *testing.T) {
	req := ShrinkRequest{
		Group: "biz", From: 100, To: 80, Used: 80, Mode: ModeSoft,
		At: Clock{Day: 2, Minute: 150}, DrainRate: 2,
	}
	ev := Evaluate(req, DefaultGuard())
	if ev.OK {
		t.Fatal("没有事务句柄时 rollback_ready 应失败，整体不应放行")
	}
	found := false
	for _, r := range ev.Results {
		if r.Code == CondRollback && !r.OK {
			found = true
		}
	}
	if !found {
		t.Fatal("应包含 rollback_ready 失败结果")
	}
}

func TestExecuteShrinkFailClosedLeavesState(t *testing.T) {
	groups, req, guard := canonicalBadRequest(t)
	tx, ev, err := ExecuteShrink(groups, req, guard)
	if !errors.Is(err, ErrShrinkGuard) {
		t.Fatalf("应返回 ErrShrinkGuard，got %v", err)
	}
	if tx != nil {
		t.Fatal("被拒绝时不应返回事务")
	}
	if ev == nil || ev.OK {
		t.Fatal("应带回失败评估")
	}
	if g := groups["biz"]; g.Limit != 100 {
		t.Fatalf("条件不满足时组上限必须保持 100，实际 %d", g.Limit)
	}
}

func TestTxRollbackRestoresQuotaImmediately(t *testing.T) {
	groups := map[string]*Group{"biz": {Name: "biz", Limit: 100, Used: 80}}
	tx := BeginTx(groups, "biz")
	if err := tx.SetLimit(groups, "biz", 40); err != nil {
		t.Fatal(err)
	}
	if groups["biz"].Limit != 40 {
		t.Fatal("事务内修改应生效")
	}
	// 砍到 40 后在用 80，准入完全无空槽。
	if Admit(groups["biz"], 1) {
		t.Fatal("上限 40/在用 80 时不应能接纳新任务")
	}
	// 砍错了：立刻回滚，额度恢复到 100。
	if err := tx.Rollback(groups); err != nil {
		t.Fatal(err)
	}
	if groups["biz"].Limit != 100 {
		t.Fatalf("回滚后上限应为 100，实际 %d", groups["biz"].Limit)
	}
	// 在用仍为 80（运行时计数不倒退），剩余 20 个槽位可立即接纳新任务。
	if !Admit(groups["biz"], 20) {
		t.Fatal("额度恢复后应能立即接纳 20 个任务")
	}
	if groups["biz"].Used != 100 {
		t.Fatalf("接纳后在用应为 100，实际 %d", groups["biz"].Used)
	}
	// 重复回滚幂等。
	if err := tx.Rollback(groups); err != nil {
		t.Fatal(err)
	}
}

func TestBatchRunnerAppliesPlanAndRollsBackAll(t *testing.T) {
	groups := map[string]*Group{"biz": {Name: "biz", Limit: 100, Used: 80}}
	plan, err := PlanBatches(CanonicalFrom, CanonicalTo, DefaultBatchPolicy())
	if err != nil {
		t.Fatal(err)
	}
	runner := NewBatchRunner("biz", groups, DefaultGuard(), ModeSoft,
		Clock{Day: 2, Minute: 150}, CanonicalDrainRate)
	history, ev, err := runner.Run(plan)
	if err != nil {
		t.Fatalf("合规分批执行失败：%v（评估 %+v）", err, ev)
	}
	if len(history) != 3 {
		t.Fatalf("应执行 3 批，实际 %d", len(history))
	}
	if groups["biz"].Limit != 40 {
		t.Fatalf("三批后上限应为 40，实际 %d", groups["biz"].Limit)
	}
	// 整体回滚：逆序恢复到计划起点 100。
	if n := runner.RollbackAll(); n != 3 {
		t.Fatalf("应回滚 3 个批次，实际 %d", n)
	}
	if groups["biz"].Limit != 100 {
		t.Fatalf("全部回滚后上限应为 100，实际 %d", groups["biz"].Limit)
	}
	if !Admit(groups["biz"], 20) {
		t.Fatal("回滚恢复额度后应可准入")
	}
}

func TestAdmitAndRelease(t *testing.T) {
	g := &Group{Name: "g", Limit: 10, Used: 8}
	if Admit(g, 3) {
		t.Fatal("超出空闲不应接纳")
	}
	if !Admit(g, 2) || g.Used != 10 {
		t.Fatal("应恰好接纳 2 个")
	}
	if Admit(g, 1) {
		t.Fatal("满额不应接纳")
	}
	Release(g, 5)
	if g.Used != 5 {
		t.Fatalf("释放后 Used=5，实际 %d", g.Used)
	}
	Release(g, 99)
	if g.Used != 0 {
		t.Fatalf("释放不应使 Used 为负，实际 %d", g.Used)
	}
}

// stringsJoin 避免在测试文件顶部为一个用法引入 strings。
func stringsJoin(xs []string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += ","
		}
		out += x
	}
	return out
}
