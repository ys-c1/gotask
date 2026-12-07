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

func TestApprovalSoDFlow(t *testing.T) {
	st, err := OpenApprovalStore(t.TempDir() + "/approval.wal")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := NewApprovalService(st)

	// 小团队规则经“配置中心”：先热发布（含规则版本与发布人审计）。
	small := SmallTeamSoDConfig()
	if err := svc.ApplyConfig(small, "cfg-owner", true, 0); err != nil {
		t.Fatal(err)
	}

	// 管理员兼任且填写依据：放行，并留下 Exempted 审计。
	req := ApprovalRequest{ID: "r1", Amount: 3000, Applicant: "alice", Approver: "alice",
		Basis: "小团队代批", AdminIDs: []string{"alice"}}
	if err := svc.Submit(req, 1); err != nil {
		t.Fatal(err)
	}
	if err := svc.Decide("r1", "alice", true, "", 2); err != nil {
		t.Fatal(err)
	}
	var exempted bool
	for _, a := range st.AuditByRequest("r1") {
		if a.Exempted && a.Pair != "" && a.Basis != "" {
			exempted = true
		}
	}
	if !exempted {
		t.Fatal("管理员兼任必须留痕（操作者/依据/角色对）")
	}

	// 大额变更同人兼任一律拒绝。
	big := ApprovalRequest{ID: "r2", Amount: small.LargeAmountThreshold, Applicant: "bob",
		Approver: "bob", Basis: "紧急", AdminIDs: []string{"bob"}}
	if err := svc.Submit(big, 3); err == nil {
		t.Fatal("大额变更不允许兼任")
	}

	// 普通请求走正常分离流程，状态与审计同事务。
	normal := ApprovalRequest{ID: "r3", Amount: 5000, Applicant: "carol", Approver: "dave"}
	if err := svc.Submit(normal, 4); err != nil {
		t.Fatal(err)
	}
	before := st.LogEntries()
	if err := svc.Decide("r3", "dave", true, "", 5); err != nil {
		t.Fatal(err)
	}
	if st.LogEntries()-before != 1 {
		t.Fatal("审批状态、决定与审计必须在同一条 WAL 事务里")
	}
}
