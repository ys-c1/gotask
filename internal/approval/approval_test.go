package approval

import (
	"errors"
	"testing"
)

func testOperator() Operator {
	return Operator{ID: "approver-zhang", Role: "approver", Scopes: []string{"approval.batch"}}
}

// TestScenarioHeadlineNumbers 核对场景的三个锚点数字：200 条、36 条违规（18%）、5 条高风险。
func TestScenarioHeadlineNumbers(t *testing.T) {
	chs := NewScenario200()
	if len(chs) != ScenarioN {
		t.Fatalf("场景应为 %d 条，实为 %d", ScenarioN, len(chs))
	}
	h := InspectScenario(chs)
	if h.ViolatingItems != ScenarioBypassCount {
		t.Fatalf("违规条目应为 %d（18%%），实为 %d", ScenarioBypassCount, h.ViolatingItems)
	}
	if h.HighRiskViolating != ScenarioHighRiskMissed {
		t.Fatalf("高风险违规条目应为 %d，实为 %d", ScenarioHighRiskMissed, h.HighRiskViolating)
	}
	if h.Compliant != ScenarioN-ScenarioBypassCount {
		t.Fatalf("合规条目应为 %d，实为 %d", ScenarioN-ScenarioBypassCount, h.Compliant)
	}
	if h.BypassRatePercent != 18.0 {
		t.Fatalf("绕过率应为 18.0%%，实为 %.2f%%", h.BypassRatePercent)
	}
	// 五条高风险漏审项的编号必须正是 165–169。
	for n := 165; n <= 169; n++ {
		c := chs[n-1]
		if !isHighRisk(c.Risk) {
			t.Fatalf("第 %d 条应为高风险，实为 %s", n, c.Risk)
		}
	}
}

// TestFieldSetEveryFieldHasRule 定出的字段集合中每个字段都必须被至少一条规则覆盖。
func TestFieldSetEveryFieldHasRule(t *testing.T) {
	rs := DefaultRuleSet()
	covered := map[string]bool{}
	for _, r := range rs.Rules {
		covered[r.Field] = true
	}
	for _, f := range FieldSet {
		if !covered[f.Name] {
			t.Errorf("必须逐条校验的字段 %s(%s) 没有任何规则覆盖", f.Name, f.Label)
		}
		if len(f.Rules) == 0 {
			t.Errorf("字段 %s 未声明覆盖规则码", f.Name)
		}
	}
	names := MandatoryFieldNames()
	if len(names) != len(FieldSet) {
		t.Fatalf("字段集合副本长度异常：%d vs %d", len(names), len(FieldSet))
	}
}

// TestPermissionGateStillEnforced 两版批量都必须先过批次权限；无权限直接拒绝且不留业务记录。
func TestPermissionGateStillEnforced(t *testing.T) {
	chs := NewScenario200()
	viewer := Operator{ID: "viewer-li", Role: "viewer"}

	svc := New(Options{})
	if _, err := svc.ApproveBatch(BatchRequest{Operator: viewer, Changes: chs}); !errors.Is(err, ErrNoPermission) {
		t.Fatalf("逐条版应拒绝无权限操作人，实得 %v", err)
	}
	if got := svc.Store().CountByStatus(); len(got) != 0 {
		t.Fatalf("权限被拒后不应有任何记录，实得 %v", got)
	}

	legacy := New(Options{})
	if _, err := legacy.ApproveBatchLegacyPermissionOnly(BatchRequest{Operator: viewer, Changes: chs}); !errors.Is(err, ErrNoPermission) {
		t.Fatalf("仅权限版也应拒绝无权限操作人，实得 %v", err)
	}
}

// TestLegacyPermissionOnlyBatchLeaks 摊开的旧批量版：权限一过，200 条全放，
// 独立 oracle 重跑规则后恰好 36 条漏检，其中 5 条高风险。
func TestLegacyPermissionOnlyBatchLeaks(t *testing.T) {
	chs := NewScenario200()
	svc := New(Options{})
	res, err := svc.ApproveBatchLegacyPermissionOnly(BatchRequest{BatchID: "LEG", Operator: testOperator(), Changes: chs})
	if err != nil {
		t.Fatal(err)
	}
	if res.Approved != 200 || res.Blocked != 0 {
		t.Fatalf("旧版应整批通过 200/阻断 0，实为 approved=%d blocked=%d", res.Approved, res.Blocked)
	}
	leaks := svc.Rules().ScanLeaks(svc.Store().ApprovedRecords())
	if len(leaks) != 36 {
		t.Fatalf("旧版漏检应为 36 条，实为 %d", len(leaks))
	}
	high := 0
	for _, l := range leaks {
		if l.HighRisk {
			high++
		}
	}
	if high != 5 {
		t.Fatalf("旧版高风险漏检应为 5 条，实为 %d", high)
	}
	// 旧版审计里没有逐条规则通过事件，只有显式标记 rule_check=skipped 的放行事件。
	if n := svc.Audit().CountAction(AuditItemApprovedLegacy); n != 200 {
		t.Fatalf("旧版 legacy 放行事件应为 200，实为 %d", n)
	}
	if n := svc.Audit().CountAction(AuditItemApproved); n != 0 {
		t.Fatalf("旧版不应产生逐条 approved 事件，实为 %d", n)
	}
	if err := svc.Audit().Verify(); err != nil {
		t.Fatalf("审计链应完整：%v", err)
	}
}

// TestPerItemBatchBlocksEveryViolation 正例逐条版：164 通过、36 阻断、漏检 0、高风险漏检 0。
func TestPerItemBatchBlocksEveryViolation(t *testing.T) {
	chs := NewScenario200()
	svc := New(Options{})
	res, err := svc.ApproveBatch(BatchRequest{BatchID: "HARD", Operator: testOperator(), Changes: chs})
	if err != nil {
		t.Fatal(err)
	}
	if res.Approved != 164 || res.Blocked != 36 || res.Failed != 0 {
		t.Fatalf("逐条版应为 164 通过/36 阻断/0 失败，实为 %d/%d/%d", res.Approved, res.Blocked, res.Failed)
	}
	for _, ir := range res.Results {
		switch ir.Status {
		case StatusBlocked:
			if len(ir.Violations) == 0 {
				t.Fatalf("阻断条目 %s 必须带违规明细", ir.ID)
			}
		case StatusApproved:
			if len(ir.Violations) != 0 {
				t.Fatalf("通过条目 %s 不应带违规", ir.ID)
			}
		default:
			t.Fatalf("意外状态 %s for %s", ir.Status, ir.ID)
		}
	}
	leaks := svc.Rules().ScanLeaks(svc.Store().ApprovedRecords())
	if len(leaks) != 0 {
		t.Fatalf("逐条版漏检应为 0，实为 %d", len(leaks))
	}
	if n := svc.Audit().CountAction(AuditItemApproved); n != 164 {
		t.Fatalf("逐条 approved 审计事件应为 164，实为 %d", n)
	}
	if n := svc.Audit().CountAction(AuditItemBlocked); n != 36 {
		t.Fatalf("blocked 审计事件应为 36，实为 %d", n)
	}
	if err := svc.Audit().Verify(); err != nil {
		t.Fatalf("审计哈希链应校验通过：%v", err)
	}
}

// TestCleanHighRiskWithControlsIsApproved 高风险不是一律封杀：控制字段齐备的高风险项应正常通过，
// 证明规则校验的是字段集合而非“看到 high 就拦”。
func TestCleanHighRiskWithControlsIsApproved(t *testing.T) {
	c := compliantBase(999)
	c.Risk = RiskCritical
	c.Env = "prod"
	c.Type = "schema"
	c.InWindow = true
	c.Backup = true
	c.SecondReviewer = "reviewer-2"
	c.RollbackPlan = "rb-999"
	c.Confirmed = true
	c.ContentHash = c.Hash()

	svc := New(Options{})
	res, err := svc.ApproveBatch(BatchRequest{Operator: testOperator(), Changes: []Change{c}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Approved != 1 || res.Blocked != 0 {
		t.Fatalf("控制齐备的高风险应通过，实为 %+v", res.Results[0])
	}
}

// TestIndependentRollbackOneItem 批量通过后按 ID 回滚一条：只撤这一条，其余合规项保持 approved。
func TestIndependentRollbackOneItem(t *testing.T) {
	chs := NewScenario200()
	svc := New(Options{})
	if _, err := svc.ApproveBatch(BatchRequest{BatchID: "RB", Operator: testOperator(), Changes: chs}); err != nil {
		t.Fatal(err)
	}

	target := ScenarioID(1)
	if _, ok := svc.Store().Effect(target); !ok {
		t.Fatal("回滚前目标条应有已应用效果")
	}
	rec, err := svc.RollbackItem(target, "复核发现内容过期，按条撤回")
	if err != nil {
		t.Fatalf("回滚单条失败：%v", err)
	}
	if rec.Status != StatusRolledBack || rec.RollbackReason == "" {
		t.Fatalf("回滚后记录状态不对：%+v", rec)
	}
	if _, ok := svc.Store().Effect(target); ok {
		t.Fatal("回滚后该条效果应被撤销")
	}

	counts := svc.Store().CountByStatus()
	if counts[StatusApproved] != 163 {
		t.Fatalf("回滚 1 条后 approved 应剩 163，实为 %d", counts[StatusApproved])
	}
	if counts[StatusRolledBack] != 1 {
		t.Fatalf("rolled_back 应为 1，实为 %d", counts[StatusRolledBack])
	}
	// 同批其他已通过条目及其效果不受影响。
	for _, n := range []int{2, 3, 100, 164} {
		id := ScenarioID(n)
		r, ok := svc.Store().Get(id)
		if !ok || r.Status != StatusApproved {
			t.Fatalf("其他合规条 %s 不应被牵连，记录=%v ok=%v", id, r, ok)
		}
		if _, ok := svc.Store().Effect(id); !ok {
			t.Fatalf("其他条 %s 的效果不应被撤销", id)
		}
	}
	if err := svc.Audit().Verify(); err != nil {
		t.Fatalf("回滚后审计链应完整：%v", err)
	}
	if n := svc.Audit().CountAction(AuditItemRolledBack); n != 1 {
		t.Fatalf("rolled_back 审计事件应为 1，实为 %d", n)
	}

	// 重复回滚同一条必须报错。
	if _, err := svc.RollbackItem(target, "再次回滚"); !errors.Is(err, ErrAlreadyRolled) {
		t.Fatalf("重复回滚应返回 ErrAlreadyRolled，实得 %v", err)
	}
	// 回滚被规则阻断的条目必须报错（它从未通过）。
	if _, err := svc.RollbackItem(ScenarioID(165), "x"); !errors.Is(err, ErrNotApproved) {
		t.Fatalf("回滚 blocked 条目应返回 ErrNotApproved，实得 %v", err)
	}
	// 不存在的条目。
	if _, err := svc.RollbackItem("CHG-NOPE", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("回滚不存在条目应返回 ErrNotFound，实得 %v", err)
	}
	// 报错后状态计数不变。
	if c := svc.Store().CountByStatus(); c[StatusApproved] != 163 || c[StatusRolledBack] != 1 {
		t.Fatalf("失败回滚不应改变状态：%v", c)
	}
}

// TestRollbackItemsEachIndependent 批量按条回滚时每条独立成败，互不连坐。
func TestRollbackItemsEachIndependent(t *testing.T) {
	chs := NewScenario200()
	svc := New(Options{})
	if _, err := svc.ApproveBatch(BatchRequest{Operator: testOperator(), Changes: chs}); err != nil {
		t.Fatal(err)
	}

	ids := []string{ScenarioID(2), ScenarioID(165) /* blocked */, "CHG-MISSING", ScenarioID(3)}
	results := svc.RollbackItems(ids, "批量按条撤回演练")
	if len(results) != 4 {
		t.Fatalf("应返回 4 条回滚结果，实为 %d", len(results))
	}
	want := map[string]string{
		ScenarioID(2):   StatusRolledBack,
		ScenarioID(165): "rollback_failed",
		"CHG-MISSING":   "rollback_failed",
		ScenarioID(3):   StatusRolledBack,
	}
	for _, ir := range results {
		if ir.Status != want[ir.ID] {
			t.Errorf("回滚结果 %s 状态应为 %s，实为 %s（err=%s）", ir.ID, want[ir.ID], ir.Status, ir.Error)
		}
	}
	// 只撤了 2、3 两条；ID 1 仍 approved（本测试没动它），其余 162 条 approved。
	if c := svc.Store().CountByStatus(); c[StatusApproved] != 162 {
		t.Fatalf("应剩 162 approved（164-2），实为 %d", c[StatusApproved])
	}
	if c := svc.Store().CountByStatus(); c[StatusRolledBack] != 2 {
		t.Fatalf("应有 2 条 rolled_back，实为 %d", c[StatusRolledBack])
	}
}

// TestPartialFailureOnlyRollsBackFailedItem 事务边界：某条应用失败时只回滚该条，
// 其余条目照常提交；失败条不留记录、不留效果。
func TestPartialFailureOnlyRollsBackFailedItem(t *testing.T) {
	chs := NewScenario200()
	failID := ScenarioID(7)
	downstreamErr := errors.New("下游变更系统 500")

	st := NewStore()
	svc := New(Options{
		Store: st,
		Apply: func(c Change) error {
			if c.ID == failID {
				return downstreamErr
			}
			return st.ApplyEffect(c.ID, "applied:"+c.Type)
		},
	})
	res, err := svc.ApproveBatch(BatchRequest{BatchID: "PARTIAL", Operator: testOperator(), Changes: chs})
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed != 1 || res.Approved != 163 || res.Blocked != 36 {
		t.Fatalf("部分失败汇总应为 163/36/1，实为 approved=%d blocked=%d failed=%d",
			res.Approved, res.Blocked, res.Failed)
	}
	var failed *ItemResult
	for i := range res.Results {
		if res.Results[i].ID == failID {
			failed = &res.Results[i]
		}
	}
	if failed == nil || failed.Status != StatusFailed || failed.Error == "" {
		t.Fatalf("失败条结果不对：%+v", failed)
	}
	// 失败条的事务已回滚：记录不存在、效果不存在。
	if _, ok := st.Get(failID); ok {
		t.Fatal("失败条回滚后不应残留审批记录")
	}
	if _, ok := st.Effect(failID); ok {
		t.Fatal("失败条回滚后不应残留下游效果")
	}
	// 其余合规条全部提交且效果在。
	if _, ok := st.Get(ScenarioID(1)); !ok {
		t.Fatal("同批其他条记录应保留")
	}
	if _, ok := st.Effect(ScenarioID(1)); !ok {
		t.Fatal("同批其他条效果应保留")
	}
	if c := st.CountByStatus(); c[StatusApproved] != 163 || c[StatusFailed] != 0 {
		// failed 不落记录（事务回滚），所以状态计数里没有 failed。
		t.Fatalf("存储状态计数异常：%v", c)
	}
	if n := svc.Audit().CountAction(AuditItemFailed); n != 1 {
		t.Fatalf("应有 1 条 item.failed 审计，实为 %d", n)
	}
	if err := svc.Audit().Verify(); err != nil {
		t.Fatalf("部分失败后审计链仍应完整：%v", err)
	}
	// 失败条没有已提交事务，按条回滚它只会得到 NotFound——这正说明“只退失败那几条”已由事务回滚完成。
	if _, err := svc.RollbackItem(failID, "重试前清理"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("已回滚的失败条应无记录可回滚，实得 %v", err)
	}
}

// TestTxUndoOrder 验证单条事务补偿按登记逆序执行。
func TestTxUndoOrder(t *testing.T) {
	var order []int
	tx := &Tx{}
	tx.AddUndo(func() { order = append(order, 1) })
	tx.AddUndo(func() { order = append(order, 2) })
	tx.AddUndo(func() { order = append(order, 3) })
	tx.Rollback()
	if len(order) != 3 || order[0] != 3 || order[1] != 2 || order[2] != 1 {
		t.Fatalf("undo 应逆序执行 3,2,1，实为 %v", order)
	}
}

// BenchmarkLegacyBatch200 反例版本：仅权限 + 整批放行（无规则）。
func BenchmarkLegacyBatch200(b *testing.B) {
	chs := NewScenario200()
	op := testOperator()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		svc := New(Options{})
		if _, err := svc.ApproveBatchLegacyPermissionOnly(BatchRequest{Operator: op, Changes: chs}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkPerItemBatch200 正例版本：逐条规则 + 逐条事务 + 审计。
func BenchmarkPerItemBatch200(b *testing.B) {
	chs := NewScenario200()
	op := testOperator()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		svc := New(Options{})
		if _, err := svc.ApproveBatch(BatchRequest{Operator: op, Changes: chs}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkPerItemRules200 只测逐条规则引擎（含 sha256 指纹重算）。
func BenchmarkPerItemRules200(b *testing.B) {
	chs := NewScenario200()
	rs := DefaultRuleSet()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = rs.ValidateAll(chs)
	}
}
