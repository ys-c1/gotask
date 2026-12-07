// Command batchaudit 复现“200 条批量审批”复核场景：
// 摊开仅权限批量版与逐条规则版，核对耗时差值与漏检条数差值，
// 并演示按条独立回滚与事务边界部分失败语义。
//
//	go run ./cmd/batchaudit            # 打印对照报告
//	go run ./cmd/batchaudit -rounds 201
//
// 结构化结果写入 ./artifacts/batch-approval-report.json（若 artifacts 目录存在）。
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"gotask/internal/approval"
)

type rollbackDemo struct {
	TargetID               string                `json:"targetId"`
	StatusAfterRollback    string                `json:"statusAfterRollback"`
	ApprovedAfter          int                   `json:"approvedAfter"`
	RolledBackAfter        int                   `json:"rolledBackAfter"`
	OtherItemStillApproved bool                  `json:"otherItemStillApproved"`
	DoubleRollbackErr      string                `json:"doubleRollbackErr,omitempty"`
	MixedRollback          []approval.ItemResult `json:"mixedRollback"`
	AuditChainOK           bool                  `json:"auditChainOK"`
}

type partialDemo struct {
	FailID           string `json:"failId"`
	Approved         int    `json:"approved"`
	Blocked          int    `json:"blocked"`
	Failed           int    `json:"failed"`
	FailedRecordGone bool   `json:"failedRecordGone"`
	FailedEffectGone bool   `json:"failedEffectGone"`
	PeerEffectKept   bool   `json:"peerEffectKept"`
	AuditChainOK     bool   `json:"auditChainOK"`
}

type reportFile struct {
	Scenario approval.Comparison  `json:"comparison"`
	Rollback rollbackDemo         `json:"rollbackDemo"`
	Partial  partialDemo          `json:"partialFailureDemo"`
	FieldSet []approval.FieldSpec `json:"fieldSet"`
}

func main() {
	rounds := flag.Int("rounds", 101, "中位数计时轮数（每轮两版各跑一次 200 条）")
	flag.Parse()

	changes := approval.NewScenario200()
	op := approval.Operator{ID: "approver-zhang", Role: "approver", Scopes: []string{"approval.batch"}}

	fmt.Println("================================================================")
	fmt.Println(" 批量审批复核：200 条变更 / 18% 绕过率 / 5 条高风险未审")
	fmt.Println("================================================================")

	printFieldSet()

	cmp := approval.RunComparison(changes, op, *rounds)
	printComparison(cmp)

	rb := runRollbackDemo(changes)
	printRollback(rb)

	pd := runPartialDemo(changes)
	printPartial(pd)

	writeJSON(reportFile{Scenario: cmp, Rollback: rb, Partial: pd, FieldSet: approval.FieldSet})
}

func printFieldSet() {
	fmt.Println("\n【必须逐条校验的字段集合】策略版本", approval.FieldSetVersion,
		"共", len(approval.FieldSet), "个字段；操作人 Role/Scopes 只在批次入口校验一次，不在集合内：")
	for i, f := range approval.FieldSet {
		fmt.Printf("  %2d. %-15s %-12s 规则 %v\n", i+1, f.Name, f.Label, f.Rules)
	}
}

func printComparison(c approval.Comparison) {
	h := c.Headline
	fmt.Println("\n【场景核对】")
	fmt.Printf("  总数=%d  合规=%d  违规条目=%d  绕过率=%.1f%%  其中高风险违规=%d  单条规则=%d(+R03批次去重)  字段数=%d\n",
		h.Total, h.Compliant, h.ViolatingItems, h.BypassRatePercent, h.HighRiskViolating, h.RuleCount, h.FieldCount)

	fmt.Println("\n【两版摊开：同一批 200 条、同一有权限审批人】")
	fmt.Printf("  %-28s | %-26s | %-26s\n", "指标", "批量版(只查权限·反例)", "逐条版(每条跑规则·正例)")
	row := func(label string, l, r any) {
		fmt.Printf("  %-28s | %-26v | %-26v\n", label, l, r)
	}
	row("入口权限校验", "1 次（角色=approver）", "1 次（角色=approver）")
	row("逐条字段规则", "0 条（规则引擎未调用）", fmt.Sprintf("%d 条单条规则 + R03 批次去重，逐条 ×200", h.RuleCount))
	row("通过(approved)", c.Legacy.Approved, c.Hardened.Approved)
	row("阻断(blocked)", c.Legacy.Blocked, c.Hardened.Blocked)
	row("失败(failed)", c.Legacy.Failed, c.Hardened.Failed)
	row("漏检(违规却已通过)", c.Legacy.Leaked, c.Hardened.Leaked)
	row("  其中高风险漏检", c.Legacy.LeakedHighRisk, c.Hardened.LeakedHighRisk)
	row("单次整批耗时(ms)", fmt.Sprintf("%.4f", c.Legacy.ElapsedMS), fmt.Sprintf("%.4f", c.Hardened.ElapsedMS))
	row("审计事件数 / 链完整", fmt.Sprintf("%d / %v", c.Legacy.AuditEvents, c.Legacy.AuditChainOK),
		fmt.Sprintf("%d / %v", c.Hardened.AuditEvents, c.Hardened.AuditChainOK))

	fmt.Println("\n【耗时差值 vs 漏检条数差值】")
	fmt.Printf("  单次：耗时 Δ = 逐条版 %.4f ms − 仅权限版 %.4f ms = %+.4f ms\n",
		c.Hardened.ElapsedMS, c.Legacy.ElapsedMS, c.TimeDeltaMS)
	if c.Rounds > 1 {
		fmt.Printf("  中位数(%d 轮)：仅权限 %.4f ms/批（%.3f µs/条）；逐条 %.4f ms/批（%.3f µs/条）\n",
			c.Rounds, c.MedianLegacyMS, c.LegacyPerItemUS, c.MedianHardenedMS, c.HardenedPerItemUS)
		fmt.Printf("  中位数耗时 Δ = %+.4f ms/批（逐条校验的额外开销）\n", c.MedianTimeDeltaMS)
	}
	fmt.Printf("  漏检 Δ = %d − %d = %+d 条（高风险 Δ = %d − %d = %+d 条）\n",
		c.Hardened.Leaked, c.Legacy.Leaked, c.LeakDelta,
		c.Hardened.LeakedHighRisk, c.Legacy.LeakedHighRisk, c.HighRiskLeakDelta)
	fmt.Println("  结论：逐条校验把 36 条违规（含 5 条高风险）漏检清零，代价是亚毫秒级的整批额外耗时；")
	fmt.Println("        仅权限版省下的那点时间，对应的是 18% 变更绕过策略。")
}

func runRollbackDemo(changes []approval.Change) rollbackDemo {
	svc := approval.New(approval.Options{})
	res, err := svc.ApproveBatch(approval.BatchRequest{BatchID: "DEMO-RB", Operator: op0(), Changes: changes})
	if err != nil {
		panic(err)
	}
	if res.Approved != 164 {
		panic(fmt.Sprintf("rollback demo expect 164 approved, got %d", res.Approved))
	}

	target := approval.ScenarioID(1)
	rec, err := svc.RollbackItem(target, "演示：按条独立回滚 CHG-0001")
	d := rollbackDemo{TargetID: target}
	if err != nil {
		panic(err)
	}
	d.StatusAfterRollback = rec.Status
	counts := svc.Store().CountByStatus()
	d.ApprovedAfter = counts[approval.StatusApproved]
	d.RolledBackAfter = counts[approval.StatusRolledBack]
	if other, ok := svc.Store().Get(approval.ScenarioID(2)); ok {
		d.OtherItemStillApproved = other.Status == approval.StatusApproved
	}

	if _, err := svc.RollbackItem(target, "重复回滚"); err != nil {
		d.DoubleRollbackErr = err.Error()
	}
	// 混合批量按条回滚：一条正常、一条 blocked、一条不存在 → 各自独立结果。
	d.MixedRollback = svc.RollbackItems([]string{
		approval.ScenarioID(2),
		approval.ScenarioID(165), // 高风险阻断条，从未通过
		"CHG-2026-9999",          // 不存在
	}, "演示：批量按条回滚，互不连坐")
	d.AuditChainOK = svc.Audit().Verify() == nil
	return d
}

func printRollback(d rollbackDemo) {
	fmt.Println("\n【按条独立回滚演示】（先逐条版通过 164 条合规项）")
	fmt.Printf("  回滚 %s → 状态 %s；回滚后 approved=%d rolled_back=%d\n",
		d.TargetID, d.StatusAfterRollback, d.ApprovedAfter, d.RolledBackAfter)
	fmt.Printf("  同批 %s 仍为 approved 且效果保留：%v（没有整批撤销合规项）\n",
		approval.ScenarioID(2), d.OtherItemStillApproved)
	fmt.Printf("  重复回滚同一条被拒绝：%s\n", d.DoubleRollbackErr)
	fmt.Println("  混合 RollbackItems 结果（每条独立事务边界）：")
	for _, ir := range d.MixedRollback {
		if ir.Error != "" {
			fmt.Printf("    - %s → %s（%s）\n", ir.ID, ir.Status, ir.Error)
		} else {
			fmt.Printf("    - %s → %s\n", ir.ID, ir.Status)
		}
	}
	fmt.Printf("  回滚后审计哈希链校验：%v\n", d.AuditChainOK)
}

func runPartialDemo(changes []approval.Change) partialDemo {
	failID := approval.ScenarioID(7)
	st := approval.NewStore()
	svc := approval.New(approval.Options{
		Store: st,
		Apply: func(c approval.Change) error {
			if c.ID == failID {
				return errors.New("下游变更系统返回 500")
			}
			return st.ApplyEffect(c.ID, "applied:"+c.Type)
		},
	})
	res, err := svc.ApproveBatch(approval.BatchRequest{BatchID: "DEMO-PARTIAL", Operator: op0(), Changes: changes})
	if err != nil {
		panic(err)
	}
	_, recGone := st.Get(failID)
	_, effGone := st.Effect(failID)
	_, peerKept := st.Effect(approval.ScenarioID(1))
	return partialDemo{
		FailID: failID, Approved: res.Approved, Blocked: res.Blocked, Failed: res.Failed,
		FailedRecordGone: !recGone, FailedEffectGone: !effGone, PeerEffectKept: peerKept,
		AuditChainOK: svc.Audit().Verify() == nil,
	}
}

func printPartial(d partialDemo) {
	fmt.Println("\n【事务边界 / 部分失败演示】（注入下游故障于", d.FailID, "）")
	fmt.Printf("  汇总：approved=%d blocked=%d failed=%d\n", d.Approved, d.Blocked, d.Failed)
	fmt.Printf("  失败条记录已随该条事务回滚（无残留）：%v；失败条效果已撤销：%v\n",
		d.FailedRecordGone, d.FailedEffectGone)
	fmt.Printf("  同批其他条效果照常提交：%v；审计链完整：%v\n", d.PeerEffectKept, d.AuditChainOK)
	fmt.Println("  语义：每条变更一个事务边界；部分失败只退失败那几条，合规通过项不受影响。")
}

func op0() approval.Operator {
	return approval.Operator{ID: "approver-zhang", Role: "approver", Scopes: []string{"approval.batch"}}
}

func writeJSON(r reportFile) {
	dir := "artifacts"
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		fmt.Println("\n[skip] artifacts/ 目录不存在，不写 JSON 报告")
		return
	}
	path := filepath.Join(dir, "batch-approval-report.json")
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "JSON 编码失败：", err)
		return
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "写报告失败：", err)
		return
	}
	fmt.Println("\n[ok] 结构化报告已写入", path)
}
