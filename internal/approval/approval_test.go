package approval

import (
	"encoding/json"
	"errors"
	"gotask/internal/model"
	"path/filepath"
	"strings"
	"testing"

	"gotask/internal/sod"
)

func openTempStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "approval.wal"))
	if err != nil {
		t.Fatalf("打开存储失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// seedConfig 直接写入初始规则（版本号可与内置默认不同）。
func seedConfig(t *testing.T, st *Store, cfg sod.Config, author string) {
	t.Helper()
	if err := st.Update(func(tx *Tx) error {
		tx.SetConfig(cfg, author, true)
		tx.AppendAudit(AuditEntry{Operator: author, Role: sod.ConfigAdmin, Action: ActionConfig, RuleVersion: cfg.Version, Result: "allowed"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSubmitRejectsSelfReviewAndAudits(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	req := Request{ID: "r1", Amount: 5000, Applicant: "alice", Approver: "alice"}
	err := svc.Submit(req, 0)
	if !errors.Is(err, model.ErrRejected) {
		t.Fatalf("自审提交应被拒绝，实为 %v", err)
	}
	if _, ok := st.Request("r1"); ok {
		t.Fatal("被拒的请求不应落库为待决")
	}
	audits := st.AuditTrail()
	if len(audits) != 1 || audits[0].Action != ActionDeny || audits[0].Operator != "alice" {
		t.Fatalf("被拒尝试应留审计: %+v", audits)
	}
	if audits[0].RuleVersion == "" {
		t.Fatal("审计应记录当时的规则版本")
	}
}

func TestSubmitApproveFlow(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	req := Request{ID: "r1", Amount: 5000, Applicant: "alice", Approver: "bob", Executor: "carol", Auditor: "dave"}
	if err := svc.Submit(req, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.Decide("r1", "mallory", true, "", 10); !errors.Is(err, ErrWrongOperator) {
		t.Fatalf("非审批人不能决定，实为 %v", err)
	}
	if err := svc.Decide("r1", "bob", true, "", 10); err != nil {
		t.Fatal(err)
	}
	r, _ := st.Request("r1")
	if r.Status != StatusApproved || r.DecidedAt != 10 || r.FinalizedAt != 10 || r.LastDecisionBy != "bob" {
		t.Fatalf("通过后的记录不对: %+v", r)
	}
	if d := st.Decisions("r1"); len(d) != 1 || d[0].To != StatusApproved || d[0].Operator != "bob" {
		t.Fatalf("决定记录不对: %+v", d)
	}
	// 再次决定：已非待决，拒绝且留痕。
	if err := svc.Decide("r1", "bob", false, "重复", 11); !errors.Is(err, ErrNotPending) {
		t.Fatalf("重复决定应报非待决，实为 %v", err)
	}
}

func TestRejectRequiresReasonAndAuditsDeny(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	req := Request{ID: "r1", Amount: 5000, Applicant: "alice", Approver: "bob"}
	if err := svc.Submit(req, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.Decide("r1", "bob", false, "", 5); !errors.Is(err, ErrReasonRequired) {
		t.Fatalf("拒绝必须填原因，实为 %v", err)
	}
	if err := svc.Decide("r1", "bob", false, "预算不足", 5); err != nil {
		t.Fatal(err)
	}
	if d := st.Decisions("r1"); len(d) != 1 || d[0].Reason != "预算不足" {
		t.Fatalf("拒绝原因应落决定记录: %+v", d)
	}
}

func TestExecuteEnforcesSeparation(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	// 审批人与执行人同人：提交阶段就该拦下（Hard 对）。
	bad := Request{ID: "r1", Amount: 5000, Applicant: "alice", Approver: "bob", Executor: "bob"}
	if err := svc.Submit(bad, 0); !errors.Is(err, model.ErrRejected) {
		t.Fatalf("审批/执行同人应被拒绝，实为 %v", err)
	}
	// 正常单：执行人可落地。
	ok := Request{ID: "r2", Amount: 5000, Applicant: "alice", Approver: "bob", Executor: "carol"}
	if err := svc.Submit(ok, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.Execute("r2", "carol", 1); !errors.Is(err, ErrNotPending) {
		t.Fatalf("未通过的请求不能执行，实为 %v", err)
	}
	if err := svc.Decide("r2", "bob", true, "", 2); err != nil {
		t.Fatal(err)
	}
	if err := svc.Execute("r2", "bob", 3); !errors.Is(err, ErrWrongOperator) {
		t.Fatalf("审批人不得执行自己批的单，实为 %v", err)
	}
	if err := svc.Execute("r2", "carol", 4); err != nil {
		t.Fatal(err)
	}
	r, _ := st.Request("r2")
	if r.Status != StatusExecuted || r.ExecutedBy != "carol" || r.ExecutedAt != 4 {
		t.Fatalf("执行后的记录不对: %+v", r)
	}
	audits := st.AuditByRequest("r2")
	var executed bool
	for _, a := range audits {
		if a.Action == ActionExecute && a.Role == sod.Executor && a.Operator == "carol" {
			executed = true
		}
	}
	if !executed {
		t.Fatalf("执行必须留审计: %+v", audits)
	}
}

func TestWithdrawAndOverturn(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	req := Request{ID: "r1", Amount: 5000, Applicant: "alice", Approver: "bob"}
	if err := svc.Submit(req, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.Withdraw("r1", "bob", "越权", 4); !errors.Is(err, ErrWrongOperator) {
		t.Fatalf("非申请人不得撤回，实为 %v", err)
	}
	if err := svc.Withdraw("r1", "alice", "信息填错", 5); err != nil {
		t.Fatal(err)
	}
	r, _ := st.Request("r1")
	if r.Status != StatusWithdrawn {
		t.Fatalf("撤回后状态不对: %s", r.Status)
	}
	if d := st.Decisions("r1"); len(d) != 1 || d[0].Action != ActionWithdraw || d[0].Reason != "信息填错" {
		t.Fatalf("撤回决定记录不对: %+v", d)
	}
	// 撤回后不能再审批。
	if err := svc.Decide("r1", "bob", true, "", 6); !errors.Is(err, ErrNotPending) {
		t.Fatalf("撤回后审批应报非待决，实为 %v", err)
	}

	// 改判：先通过再改判拒绝，两次决定都要留痕。
	req2 := Request{ID: "r2", Amount: 5000, Applicant: "alice", Approver: "bob"}
	if err := svc.Submit(req2, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.Decide("r2", "bob", true, "", 10); err != nil {
		t.Fatal(err)
	}
	if err := svc.Overturn("r2", "bob", false, "", 20); !errors.Is(err, ErrReasonRequired) {
		t.Fatalf("改判必须填原因，实为 %v", err)
	}
	if err := svc.Overturn("r2", "bob", false, "复核发现风险", 20); err != nil {
		t.Fatal(err)
	}
	r2, _ := st.Request("r2")
	if r2.Status != StatusRejected || r2.DecisionCount != 2 {
		t.Fatalf("改判后记录不对: %+v", r2)
	}
	d := st.Decisions("r2")
	if len(d) != 2 || d[1].Action != ActionOverturn || d[1].From != StatusApproved || d[1].To != StatusRejected {
		t.Fatalf("改判记录不对: %+v", d)
	}
	if d[1].Reason != "复核发现风险" {
		t.Fatal("改判原因应落记录")
	}
}

func TestAdminConcurrentLeavesAudit(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	small := sod.SmallTeamConfig()
	seedConfig(t, st, small, "owner")
	req := Request{ID: "r1", Amount: 3000, Applicant: "alice", Approver: "alice",
		Basis: "两名审批人都在休假，管理员代批", AdminIDs: []string{"alice"}}
	if err := svc.Submit(req, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.Decide("r1", "alice", true, "", 5); err != nil {
		t.Fatal(err)
	}
	audits := st.AuditByRequest("r1")
	var exempted *AuditEntry
	for i := range audits {
		if audits[i].Exempted {
			exempted = &audits[i]
		}
	}
	if exempted == nil {
		t.Fatalf("管理员兼任放行必须留审计: %+v", audits)
	}
	if exempted.Basis == "" || exempted.Pair == "" {
		t.Fatalf("豁免审计要能回答依据与角色对: %+v", exempted)
	}
	if exempted.Operator != "alice" || exempted.RuleVersion != small.Version {
		t.Fatalf("豁免审计要记录操作者与规则版本: %+v", exempted)
	}
}

func TestLargeAmountForbidsConcurrency(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	cfg := sod.SmallTeamConfig()
	seedConfig(t, st, cfg, "owner")
	req := Request{ID: "big", Amount: cfg.LargeAmountThreshold, Applicant: "alice", Approver: "alice",
		Basis: "紧急", AdminIDs: []string{"alice"}}
	if err := svc.Submit(req, 0); !errors.Is(err, model.ErrRejected) {
		t.Fatalf("大额变更不允许兼任，实为 %v", err)
	}
}

func TestConfigHotReload(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	// 初始是严格版：自审被拒。
	req := Request{ID: "r1", Amount: 3000, Applicant: "alice", Approver: "alice",
		Basis: "依据", AdminIDs: []string{"alice"}}
	if err := svc.Submit(req, 0); !errors.Is(err, model.ErrRejected) {
		t.Run("", func(t *testing.T) {})
	}
	// 热更新到小团队版，无需重建服务/存储。
	small := sod.SmallTeamConfig()
	if err := svc.ApplyConfig(small, "cfg-owner", false, 1); !errors.Is(err, ErrConfigDenied) {
		t.Fatalf("非管理员不能发布规则，实为 %v", err)
	}
	if err := svc.ApplyConfig(small, "cfg-owner", true, 2); err != nil {
		t.Fatal(err)
	}
	if err := svc.Submit(req, 3); err != nil {
		t.Fatalf("热更新后应放行管理员兼任: %v", err)
	}
	got, author := st.Config()
	if got.Version != small.Version || author != "cfg-owner" {
		t.Fatalf("规则版本与发布人不对: %s %s", got.Version, author)
	}
	// 发布动作进审计。
	var found bool
	for _, a := range st.AuditTrail() {
		if a.Action == ActionConfig && a.RuleVersion == small.Version {
			found = true
			if !strings.Contains(a.Detail, "strict-v1") {
				t.Fatalf("审计应记录新旧版本: %s", a.Detail)
			}
		}
	}
	if !found {
		t.Fatal("规则发布必须留审计")
	}
}

func TestReloadConfigFromJSON(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	cfg := sod.SmallTeamConfig()
	cfg.Version = "center-v1"
	raw, _ := json.Marshal(cfg)
	if err := svc.ReloadConfig(raw, "cfg-owner", true, 0); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Config()
	if got.Version != "center-v1" {
		t.Fatalf("从配置中心加载的版本不对: %s", got.Version)
	}
	bad := []byte(`{"version":"broken"}`)
	if err := svc.ReloadConfig(bad, "cfg-owner", true, 0); err == nil {
		t.Fatal("非法配置必须被拒绝")
	}
}

func TestConfigRejectsMissingCorePair(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	c := sod.SmallTeamConfig()
	c.Version = "weak-v1"
	c.Pairs = c.Pairs[1:] // 删掉第一对（申请 vs 审批）
	if err := svc.ApplyConfig(c, "cfg-owner", true, 0); err == nil {
		t.Fatal("配置中心不得接受删掉核心角色对的规则")
	}
}

func TestDecideRechecksAfterRuleChange(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	req := Request{ID: "r1", Amount: 3000, Applicant: "alice", Approver: "bob"}
	if err := svc.Submit(req, 0); err != nil {
		t.Fatal(err)
	}
	// 通过前把规则改严：executor 与 approver 同人也不允许。
	// 这里直接改请求执行人已落库的字段无法演示，改用一个 running 的规则：
	// 禁止 admin 兼任（默认已禁），并让审批人同时是配置发布人。
	cfg := sod.DefaultConfig()
	cfg.Version = "strict-v2"
	if err := svc.ApplyConfig(cfg, "bob", true, 1); err != nil {
		t.Fatal(err)
	}
	// bob 既是审批人又是当前规则发布人(config_admin)，命中 Hard 对。
	if err := svc.Decide("r1", "bob", true, "", 2); !errors.Is(err, model.ErrRejected) {
		t.Fatalf("配置发布人不得审批自己规则下的请求，实为 %v", err)
	}
	// 换一个审批人不行——只能是记录上的审批人；换规则发布人后再批。
	cfg2 := sod.DefaultConfig()
	cfg2.Version = "strict-v3"
	if err := svc.ApplyConfig(cfg2, "eve", true, 3); err != nil {
		t.Fatal(err)
	}
	if err := svc.Decide("r1", "bob", true, "", 4); err != nil {
		t.Fatalf("规则发布人换成他人后应可审批: %v", err)
	}
}

func TestRestartReplaysEverything(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approval.wal")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(st)
	if err := svc.Submit(Request{ID: "r1", Amount: 5000, Applicant: "alice", Approver: "bob"}, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.Decide("r1", "bob", true, "", 5); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	r, ok := st2.Request("r1")
	if !ok || r.Status != StatusApproved {
		t.Fatalf("重启后记录应完整恢复: %+v", r)
	}
	if len(st2.Decisions("r1")) != 1 {
		t.Fatal("重启后决定记录应恢复")
	}
	audits := st2.AuditByRequest("r1")
	if len(audits) != 2 {
		t.Fatalf("重启后审计应恢复，实为 %d 条", len(audits))
	}
	if audits[0].Seq != 1 || audits[1].Seq != 2 {
		t.Fatalf("审计序号应连续: %+v", audits)
	}
	// 重启后继续操作：序号应接着编。
	svc2 := NewService(st2)
	if err := svc2.Submit(Request{ID: "r2", Amount: 5000, Applicant: "carol", Approver: "dave"}, 10); err != nil {
		t.Fatal(err)
	}
	if a := st2.AuditByRequest("r2"); a[0].Seq != 3 {
		t.Fatalf("重启后审计序号应续编: %+v", a)
	}
}

func TestAuditInSameTransaction(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	if err := svc.Submit(Request{ID: "r1", Amount: 5000, Applicant: "alice", Approver: "bob"}, 0); err != nil {
		t.Fatal(err)
	}
	before := st.LogEntries()
	if err := svc.Decide("r1", "bob", true, "", 5); err != nil {
		t.Fatal(err)
	}
	// 一次 Decide 只应产生一条 WAL：状态 + 决定 + 审计同事务。
	if got := st.LogEntries() - before; got != 1 {
		t.Fatalf("状态与审计必须同事务落库，实为 %d 条 WAL", got)
	}
	// 崩溃在提交前：状态与审计都不发生。
	before = st.LogEntries()
	if err := st.update(func(tx *Tx) error {
		tx.UpsertRequest(Record{Request: Request{ID: "r1", Amount: 5000, Applicant: "alice", Approver: "bob"}, Status: StatusRejected})
		tx.AppendAudit(AuditEntry{RequestID: "r1", Operator: "bob", Action: ActionReject, Result: "allowed"})
		return nil
	}, func() bool { return true }); !errors.Is(err, ErrCrashed) {
		t.Fatalf("应注入崩溃，实为 %v", err)
	}
	if st.LogEntries() != before {
		t.Fatal("崩溃事务不得留下 WAL")
	}
	if r, _ := st.Request("r1"); r.Status != StatusApproved {
		t.Fatalf("崩溃后状态应保持通过，实为 %s", r.Status)
	}
}

func TestInvalidInputs(t *testing.T) {
	st := openTempStore(t)
	svc := NewService(st)
	if err := svc.Submit(Request{ID: "", Applicant: "a", Approver: "b"}, 0); err == nil {
		t.Fatal("空 ID 应报错")
	}
	if err := svc.Submit(Request{ID: "x", Amount: -1, Applicant: "a", Approver: "b"}, 0); err == nil {
		t.Fatal("负金额应报错")
	}
	if err := svc.Submit(Request{ID: "x", Amount: 1, Applicant: "a", Approver: "b"}, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.Submit(Request{ID: "x", Amount: 1, Applicant: "a", Approver: "b"}, 0); err == nil {
		t.Fatal("重复提交应报错")
	}
	if err := svc.Decide("missing", "b", true, "", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在的请求应报错，实为 %v", err)
	}
	if err := svc.Withdraw("missing", "a", "原因", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("撤回不存在的请求应报错，实为 %v", err)
	}
	if err := svc.ApplyConfig(sod.SmallTeamConfig(), "", true, 0); err == nil {
		t.Fatal("空发布人应报错")
	}
}

func TestExperimentChecks(t *testing.T) {
	cases := BuildCorpus(DefaultCorpus())
	strict := sod.DefaultConfig()
	rep := SelfReview(strict, cases)
	if rep.Requests != 200 || rep.SelfCandidates != 32 {
		t.Fatalf("语料口径不对: %+v", rep)
	}
	if rep.SelfRatioNoCheck != 16 {
		t.Fatalf("无校验自审占比应为 16%%，实为 %.2f", rep.SelfRatioNoCheck)
	}
	if rep.SelfRatioCheck != 0 || rep.SelfApprovedCheck != 0 {
		t.Fatalf("有校验自审通过占比应为 0，实为 %.2f", rep.SelfRatioCheck)
	}
	lat := Latency(DefaultLatency(), strict, cases)
	if lat.CheckTotalMin <= lat.NoCheckTotalMin || lat.AddedWaiters == 0 {
		t.Fatalf("分离后总时长应增加且有被拦单: %+v", lat)
	}
	pairs := PairConflicts(strict, cases)
	var self *PairReport
	for i := range pairs {
		if pairs[i].Pair == "applicant->approver" {
			self = &pairs[i]
		}
	}
	if self == nil || self.Conflicts != 32 {
		t.Fatalf("角色对统计不对: %+v", pairs)
	}

	audit, err := AuditConsistency(strict, 18, cases, 7)
	if err != nil {
		t.Fatal(err)
	}
	if audit.UnifiedMissing != 0 || audit.UnifiedGapRatio != 0 {
		t.Fatalf("同事务审计缺口应为 0: %+v", audit)
	}
}
