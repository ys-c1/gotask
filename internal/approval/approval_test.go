package approval

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// newTestChain 建一条保留历史的审批链。
func newTestChain(t *testing.T) *Chain {
	t.Helper()
	c, err := NewChain("chain-1")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// seedApproved 提交并让两位审批人全部通过，再挂一个事务。
func seedApproved(t *testing.T) (*Chain, *MemoryNotifier, int) {
	t.Helper()
	c, err := NewChain("chain-1")
	if err != nil {
		t.Fatal(err)
	}
	mem := c.memory
	if _, err := c.Submit("applicant", "v1", []string{"alice", "bob"}, 10); err != nil {
		t.Fatal(err)
	}
	if err := c.AttachTransaction("TX-1", 1, 15); err != nil {
		t.Fatal(err)
	}
	if err := c.Approve(1, "alice", 20); err != nil {
		t.Fatal(err)
	}
	if err := c.Approve(1, "bob", 30); err != nil {
		t.Fatal(err)
	}
	return c, mem, 1
}

// TestWithdrawRetainsHistory 撤回必须保留审批历史：提交、审批、结论、事务挂载
// 记录一条不少，轮次冻结为 withdrawn。
func TestWithdrawRetainsHistory(t *testing.T) {
	c, _, no := seedApproved(t)
	want := RecordKindsBefore(c, no)
	if len(want) != 5 { // submit + 2 approve + decision + txn_attach
		t.Fatalf("初始记录数不对: %v", want)
	}
	if err := c.Withdraw("applicant", "需求变更", 50); err != nil {
		t.Fatal(err)
	}
	round, ok := c.Round(no)
	if !ok || round.State != StateWithdrawn {
		t.Fatalf("轮次应撤回: %+v", round)
	}
	got := RecordKindsBefore(c, no)
	if len(got) < len(want) {
		t.Fatalf("撤回丢了历史: 之前 %v，之后 %v", want, got)
	}
	for _, kind := range []string{KindSubmit, KindApprove, KindDecision, KindTxAttach} {
		if !contains(got, kind) {
			t.Fatalf("撤回后缺少 %s 记录: %v", kind, got)
		}
	}
	if round.PayloadHash == "" {
		t.Fatal("撤回后版本摘要丢失")
	}
	if !strings.Contains(strings.Join(got, ","), KindWithdraw) {
		t.Fatal("撤回动作本身必须留痕")
	}
}

// TestWithdrawNotifiesApprovers 撤回必须通知已审批的人，未参与审批的人不打扰。
func TestWithdrawNotifiesApprovers(t *testing.T) {
	c, mem, no := seedApproved(t)
	if err := c.Withdraw("applicant", "需求变更", 50); err != nil {
		t.Fatal(err)
	}
	events := mem.Events()
	if len(events) != 2 {
		t.Fatalf("应通知 2 位已审批人，实为 %d: %+v", len(events), events)
	}
	recipients := map[string]bool{}
	for _, e := range events {
		recipients[e.Recipient] = true
		if e.Round != no {
			t.Fatalf("通知轮次不对: %+v", e)
		}
		if !strings.Contains(e.Message, "不再生效") {
			t.Fatalf("通知未说明旧版本失效: %s", e.Message)
		}
	}
	if !recipients["alice"] || !recipients["bob"] {
		t.Fatalf("通知对象不完整: %v", recipients)
	}
	// 通知必须同时有审计记录。
	kinds := RecordKindsBefore(c, no)
	countNotify := 0
	for _, k := range kinds {
		if k == KindNotify {
			countNotify++
		}
	}
	if countNotify != 2 {
		t.Fatalf("通知审计记录应为 2，实为 %d", countNotify)
	}
}

// TestWithdrawNotifiesOnlyDecided 名单里未作出决定的人不应收到“你批的那版失效”通知。
func TestWithdrawNotifiesOnlyDecided(t *testing.T) {
	c := newTestChain(t)
	if _, err := c.Submit("applicant", "v1", []string{"alice", "bob", "carol"}, 10); err != nil {
		t.Fatal(err)
	}
	if err := c.Approve(1, "alice", 20); err != nil {
		t.Fatal(err)
	}
	if err := c.Withdraw("applicant", "暂停", 30); err != nil {
		t.Fatal(err)
	}
	if got := c.Notifications(); len(got) != 1 || got[0].Recipient != "alice" {
		t.Fatalf("只应通知已作出决定的 alice，实为 %+v", got)
	}
}

// TestWithdrawBatchNotificationAtomic 实现 BatchNotifier 时整批发送，
// 不会出现部分人已收到、撤回却失败的情况。
func TestWithdrawBatchNotificationAtomic(t *testing.T) {
	batch := &countingBatch{}
	c, err := NewChain("chain-1", WithNotifier(batch))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Submit("applicant", "v1", []string{"alice", "bob"}, 10); err != nil {
		t.Fatal(err)
	}
	if err := c.Approve(1, "alice", 20); err != nil {
		t.Fatal(err)
	}
	if err := c.Approve(1, "bob", 30); err != nil {
		t.Fatal(err)
	}
	if err := c.Withdraw("applicant", "需求变更", 40); err != nil {
		t.Fatal(err)
	}
	if batch.singleCalls != 0 || batch.batchCalls != 1 || batch.batchSize != 2 {
		t.Fatalf("应整批发送一次两条: %+v", batch)
	}
}

type countingBatch struct {
	singleCalls, batchCalls, batchSize int
}

func (b *countingBatch) Notify(Notification) error { b.singleCalls++; return nil }

func (b *countingBatch) NotifyAll(ns []Notification) error {
	b.batchCalls++
	b.batchSize = len(ns)
	return nil
}

// TestWithdrawNotificationFailureRollsBack 通知失败时撤回不生效，状态与记录都不变。
func TestWithdrawNotificationFailureRollsBack(t *testing.T) {
	c, err := NewChain("chain-1", WithNotifier(failingNotifier{}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Submit("applicant", "v1", []string{"alice"}, 10); err != nil {
		t.Fatal(err)
	}
	if err := c.Approve(1, "alice", 20); err != nil {
		t.Fatal(err)
	}
	if err := c.Withdraw("applicant", "需要改", 30); !errors.Is(err, errNotifyFailed) {
		t.Fatalf("通知失败应阻止撤回，实为 %v", err)
	}
	if c.State() != StateApproved {
		t.Fatalf("通知失败后轮次不应撤回，实为 %s", c.State())
	}
	kinds := RecordKindsBefore(c, 1)
	if contains(kinds, KindWithdraw) || contains(kinds, KindNotify) {
		t.Fatalf("通知失败后不应留下撤回痕迹: %v", kinds)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

var errNotifyFailed = errString("通知通道不可用")

type failingNotifier struct{}

func (failingNotifier) Notify(Notification) error { return errNotifyFailed }

// TestWithdrawOnlySubmitter 只有申请人能撤回。
func TestWithdrawOnlySubmitter(t *testing.T) {
	c, _, _ := seedApproved(t)
	if err := c.Withdraw("alice", "越权", 50); !errors.Is(err, ErrNotSubmitter) {
		t.Fatalf("非申请人撤回应被拒绝，实为 %v", err)
	}
}

// TestWithdrawFromPending 待审批阶段也能撤回，尚未审批的人不收到通知。
func TestWithdrawFromPending(t *testing.T) {
	c := newTestChain(t)
	if _, err := c.Submit("applicant", "v1", []string{"alice", "bob"}, 10); err != nil {
		t.Fatal(err)
	}
	if err := c.Approve(1, "alice", 20); err != nil {
		t.Fatal(err)
	}
	if err := c.Withdraw("applicant", "暂停", 30); err != nil {
		t.Fatal(err)
	}
	if got := len(c.Notifications()); got != 1 {
		t.Fatalf("只应通知已审批的 alice，实为 %d", got)
	}
	if c.State() != StateWithdrawn {
		t.Fatalf("应撤回，实为 %s", c.State())
	}
}

// TestResubmitNewRoundOldReadOnly 重提必须开新轮次号，旧轮次只读。
func TestResubmitNewRoundOldReadOnly(t *testing.T) {
	c, _, old := seedApproved(t)
	if err := c.Withdraw("applicant", "需求变更", 50); err != nil {
		t.Fatal(err)
	}
	// 已撤回后不能再用 Submit 复用旧轮次号。
	if _, err := c.Submit("applicant", "v2", []string{"alice"}, 60); !errors.Is(err, ErrUseResubmit) {
		t.Fatalf("撤回后 Submit 应要求改走 Resubmit，实为 %v", err)
	}
	newNo, err := c.Resubmit("applicant", "v2", []string{"alice", "bob"}, 60)
	if err != nil {
		t.Fatal(err)
	}
	if newNo <= old {
		t.Fatalf("重提轮次号必须更大: old=%d new=%d", old, newNo)
	}
	if c.CurrentRoundNo() != newNo {
		t.Fatalf("当前轮次应为新轮次 %d，实为 %d", newNo, c.CurrentRoundNo())
	}
	newRound, _ := c.Round(newNo)
	if newRound.Parent != old {
		t.Fatalf("新轮次 parent 应指向旧轮次 %d，实为 %d", old, newRound.Parent)
	}
	if newRound.State != StatePending {
		t.Fatalf("新轮次应为待审批，实为 %s", newRound.State)
	}
	// 旧轮次只读：任何写入都拒绝。
	if err := c.Approve(old, "alice", 70); !errors.Is(err, ErrRoundReadOnly) {
		t.Fatalf("旧轮次审批应被拒绝，实为 %v", err)
	}
	if err := c.AttachTransaction("TX-OLD", old, 70); !errors.Is(err, ErrRoundReadOnly) {
		t.Fatalf("旧轮次挂事务应被拒绝，实为 %v", err)
	}
	oldRound, _ := c.Round(old)
	if len(oldRound.Records) == 0 || oldRound.State != StateWithdrawn {
		t.Fatalf("旧轮次记录与状态应保持: %+v", oldRound)
	}
	// 重提记录携带 parent。
	kinds := RecordKindsBefore(c, newNo)
	if !contains(kinds, KindResubmit) {
		t.Fatalf("新轮次应留下 resubmit 记录: %v", kinds)
	}
	for _, r := range c.Records() {
		if r.Kind == KindResubmit && r.Parent != old {
			t.Fatalf("resubmit 记录 parent 应为 %d，实为 %d", old, r.Parent)
		}
	}
}

// TestOldTransactionCannotMerge 旧轮次事务标记 withdrawn，禁止合并进新轮次。
func TestOldTransactionCannotMerge(t *testing.T) {
	c, _, _ := seedApproved(t)
	if err := c.Withdraw("applicant", "需求变更", 50); err != nil {
		t.Fatal(err)
	}
	tx, ok := c.Transaction("TX-1")
	if !ok || tx.State != TxWithdrawn || tx.WithdrawnAt == 0 {
		t.Fatalf("旧事务应标记 withdrawn: %+v ok=%v", tx, ok)
	}
	if _, err := c.Resubmit("applicant", "v2", []string{"alice"}, 60); err != nil {
		t.Fatal(err)
	}
	if err := c.MergeTransaction("TX-1"); !errors.Is(err, ErrTransactionWithdrawn) {
		t.Fatalf("旧事务不得合并进新轮次，实为 %v", err)
	}
	// 新轮次的事务可以正常登记与合并。
	if err := c.AttachTransaction("TX-2", 2, 70); err != nil {
		t.Fatal(err)
	}
	if err := c.MergeTransaction("TX-2"); err != nil {
		t.Fatalf("新轮次事务应可合并: %v", err)
	}
}

// TestExportByRound 导出的状态可按轮次号逐条核对。
func TestExportByRound(t *testing.T) {
	c, _, old := seedApproved(t)
	if err := c.Withdraw("applicant", "需求变更", 50); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Resubmit("applicant", "v2", []string{"alice", "bob"}, 60); err != nil {
		t.Fatal(err)
	}
	if err := c.Approve(2, "alice", 70); err != nil {
		t.Fatal(err)
	}
	ex := c.Export()
	if len(ex.Rounds) != 2 {
		t.Fatalf("应导出 2 轮，实为 %d", len(ex.Rounds))
	}
	for i, r := range ex.Rounds {
		if r.No == 0 || (i > 0 && r.No <= ex.Rounds[i-1].No) {
			t.Fatalf("轮次号应递增: %+v", ex.Rounds)
		}
		recs, err := c.RecordsByRound(r.No)
		if err != nil {
			t.Fatalf("轮次 %d 记录错位: %v", r.No, err)
		}
		if len(recs) == 0 {
			t.Fatalf("轮次 %d 没有审计记录", r.No)
		}
		for _, rec := range recs {
			if rec.Round != r.No {
				t.Fatalf("记录 seq=%d 属于轮次 %d，却出现在 %d", rec.Seq, rec.Round, r.No)
			}
			if rec.Seq <= 0 {
				t.Fatalf("记录序号应单调: %+v", rec)
			}
		}
	}
	// 扁平记录流与每轮记录一致，且按轮次号、Seq 排序。
	flat := ex.Records
	if len(flat) != len(c.Records()) {
		t.Fatalf("扁平流条数不一致")
	}
	for i := 1; i < len(flat); i++ {
		a, b := flat[i-1], flat[i]
		if a.Round > b.Round || (a.Round == b.Round && a.Seq > b.Seq) {
			t.Fatalf("扁平流未按轮次/序号排序: %+v 后接 %+v", a, b)
		}
	}
	data, err := c.ExportJSON()
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip Export
	if err := json.Unmarshal(data, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if roundTrip.CurrentRound != c.CurrentRoundNo() || len(roundTrip.Rounds) != 2 {
		t.Fatalf("导出 JSON 往返不一致: %+v", roundTrip)
	}
	if old >= roundTrip.CurrentRound {
		t.Fatalf("当前轮次应大于被撤回的旧轮次: old=%d current=%d", old, roundTrip.CurrentRound)
	}
}

// TestExportDoesNotMutate 导出返回副本，改动不影响内部状态。
func TestExportDoesNotMutate(t *testing.T) {
	c, _, _ := seedApproved(t)
	ex := c.Export()
	ex.Rounds[0].State = "tampered"
	ex.Rounds[0].Records[0].Kind = "tampered"
	if r, _ := c.Round(1); r.State != StateApproved || r.Records[0].Kind != KindSubmit {
		t.Fatalf("导出应返回副本: %+v", r)
	}
}

// TestApproveRejectRules 审批名单、重复决定、驳回终态。
func TestApproveRejectRules(t *testing.T) {
	c := newTestChain(t)
	if _, err := c.Submit("applicant", "v1", nil, 10); !errors.Is(err, ErrNoApprovers) {
		t.Fatalf("空审批人应报错，实为 %v", err)
	}
	if _, err := c.Submit("applicant", "v1", []string{"alice", "alice"}, 10); err == nil {
		t.Fatal("重复审批人应报错")
	}
	if _, err := c.Submit("applicant", "v1", []string{"alice", "bob"}, 10); err != nil {
		t.Fatal(err)
	}
	if err := c.Approve(1, "carol", 20); !errors.Is(err, ErrUnknownApprover) {
		t.Fatalf("非名单审批人应被拒绝，实为 %v", err)
	}
	if err := c.Approve(1, "alice", 20); err != nil {
		t.Fatal(err)
	}
	if err := c.Approve(1, "alice", 21); !errors.Is(err, ErrAlreadyDecided) {
		t.Fatalf("重复决定应被拒绝，实为 %v", err)
	}
	if err := c.Reject(1, "bob", 22); err != nil {
		t.Fatal(err)
	}
	if c.State() != StateRejected {
		t.Fatalf("任一驳回后应为 rejected，实为 %s", c.State())
	}
	if err := c.Approve(1, "bob", 23); !errors.Is(err, ErrNotPending) {
		t.Fatalf("已驳回轮次不应再接受审批，实为 %v", err)
	}
}

// TestSubmitTwiceRejected 未撤回不能重复提交。
func TestSubmitTwiceRejected(t *testing.T) {
	c := newTestChain(t)
	if _, err := c.Submit("applicant", "v1", []string{"alice"}, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Submit("applicant", "v2", []string{"alice"}, 20); !errors.Is(err, ErrAlreadySubmitted) {
		t.Fatalf("重复提交应被拒绝，实为 %v", err)
	}
}

// TestResubmitBeforeSubmit 从未提交过不能重提。
func TestResubmitBeforeSubmit(t *testing.T) {
	c := newTestChain(t)
	if _, err := c.Resubmit("applicant", "v1", []string{"alice"}, 10); err == nil {
		t.Fatal("未提交过不应能重提")
	}
}

// TestRetentionRulesCoverAllKinds 必留集合必须覆盖所有会产生记录的 kind。
func TestRetentionRulesCoverAllKinds(t *testing.T) {
	all := []string{KindSubmit, KindApprove, KindReject, KindDecision, KindWithdraw,
		KindNotify, KindResubmit, KindTxAttach, KindTxWithdraw}
	kinds := RetainedKinds()
	for _, k := range all {
		if !contains(kinds, k) {
			t.Fatalf("必留集合缺少 %s", k)
		}
	}
	for _, rule := range RetentionRules() {
		if !rule.Required || len(rule.Fields) == 0 || rule.Reason == "" {
			t.Fatalf("保留规则不完整: %+v", rule)
		}
	}
}

// RecordKindsBefore 返回某轮次的记录类型序列。
func RecordKindsBefore(c *Chain, no int) []string {
	recs, err := c.RecordsByRound(no)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.Kind)
	}
	return out
}
