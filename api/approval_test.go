package api

import "testing"

// TestBatchApprovalEntry 验证 api 对外入口暴露的批量审批能力端到端可用。
func TestBatchApprovalEntry(t *testing.T) {
	chs := NewScenario200()
	if len(chs) != 200 {
		t.Fatalf("场景应为 200 条，实为 %d", len(chs))
	}
	rs := DefaultApprovalRuleSet()
	if len(rs.Rules) < 16 {
		t.Fatalf("默认规则集应至少含 16 条单条规则，实为 %d", len(rs.Rules))
	}
	svc := NewApprovalService(ApprovalOptions{})
	res, err := svc.ApproveBatch(BatchRequest{
		BatchID:  "API-SMOKE",
		Operator: ApprovalOperator{ID: "u1", Role: "approver"},
		Changes:  chs,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Approved != 164 || res.Blocked != 36 {
		t.Fatalf("api 入口批量结果应为 164/36，实为 %d/%d", res.Approved, res.Blocked)
	}
	rec, err := svc.RollbackItem(chs[0].ID, "api 冒烟回滚")
	if err != nil || rec.Status != "rolled_back" {
		t.Fatalf("api 入口按条回滚失败：rec=%+v err=%v", rec, err)
	}
	if err := NewAuditLog().Verify(); err != nil {
		t.Fatal(err)
	}
}
