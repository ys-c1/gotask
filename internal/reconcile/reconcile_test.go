package reconcile

import (
	"testing"

	"gotask/internal/dag"
	"gotask/internal/dlq"
	"gotask/internal/model"
)

func TestReconcileFindsHalfDone(t *testing.T) {
	ledger := Ledger{
		// 外部钱已扣、账面未回滚：典型半完成。
		"debit": {Committed: false, Reverted: false, Effect: model.EffectPresent},
		// 外部无副作用：一致。
		"order": {Committed: true, Reverted: true, Effect: model.EffectAbsent},
	}
	got := Reconcile("r1", ledger)
	if len(got) != 1 || got[0].Kind != FindingHalfDone || got[0].Step != "debit" {
		t.Fatalf("应识别出 1 条半完成：%+v", got)
	}
}

func TestReconcileFindsAmbiguous(t *testing.T) {
	ledger := Ledger{
		"debit": {Committed: false, Reverted: false, Effect: model.EffectUnknown},
	}
	got := Reconcile("r1", ledger)
	if len(got) != 1 || got[0].Kind != FindingAmbiguous {
		t.Fatalf("unknown 应识别为 ambiguous：%+v", got)
	}
}

func TestReconcileRevertedIsClean(t *testing.T) {
	ledger := Ledger{
		"debit": {Committed: true, Reverted: true, Effect: model.EffectAbsent},
	}
	if got := Reconcile("r1", ledger); len(got) != 0 {
		t.Fatalf("已回滚且外部无残留应无发现：%+v", got)
	}
}

// TestReconcileClaimedRevertButStillPresent 账面声称已回滚、外部仍在：照样报半完成。
func TestReconcileClaimedRevertButStillPresent(t *testing.T) {
	ledger := Ledger{
		"debit": {Committed: true, Reverted: true, Effect: model.EffectPresent},
	}
	got := Reconcile("r1", ledger)
	if len(got) != 1 || got[0].Kind != FindingHalfDone {
		t.Fatalf("假回滚必须按半完成报出：%+v", got)
	}
}

func TestWithDLQDedup(t *testing.T) {
	q := dlq.New()
	q.Enqueue([]dag.DLQEntry{
		{RunID: "r1", Step: "debit", Action: dag.ActionProbeUnknown, Reason: "x"},
		{RunID: "r2", Step: "ship", Action: dag.ActionCompFailed, Reason: "y"},
	})
	// r1/debit 已有 ambiguous 发现，DLQ 合并时去重；r2/ship 新增 dlq-open。
	base := []Finding{{RunID: "r1", Step: "debit", Kind: FindingAmbiguous}}
	got := WithDLQ(base, q)
	if len(got) != 2 {
		t.Fatalf("合并后应 2 条（去重 1 条）：%+v", got)
	}
	var kinds []string
	for _, f := range got {
		kinds = append(kinds, f.Kind)
	}
	if !contains(kinds, FindingDLQOpen) {
		t.Fatalf("应包含 dlq-open：%v", kinds)
	}
}

func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}
