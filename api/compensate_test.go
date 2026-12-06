package api

import (
	"errors"
	"testing"
)

// TestCompensationDLQReconcileChain 经对外门面走完全链路：
// 失败带回查 → 回查 unknown → 进死信 → 人工处理前清不掉 → 对账能识别。
func TestCompensationDLQReconcileChain(t *testing.T) {
	g := NewGraph()
	_ = g.Add(Step{Name: "order", Fn: func() error { return nil }, Comp: func() error { return nil }})
	_ = g.Add(Step{
		Name: "debit",
		Deps: []string{"order"},
		Fn:   func() error { return errors.New("扣款响应超时") },
		Comp: func() error { return nil },
		Check: func() (string, error) {
			return EffectUnknown, nil // 回查给不出确定结论
		},
	})
	run, err := g.Run(nil)
	if err == nil || run.Failed != "debit" {
		t.Fatalf("应在 debit 失败：%+v", run)
	}

	// 补偿集合必须包含失败步。
	set := CompensationSet(g, run)
	found := false
	for _, s := range set {
		if s == "debit" {
			found = true
		}
	}
	if !found {
		t.Fatalf("补偿集合漏了失败步：%v", set)
	}

	rep := CompensateRun(g, run)
	if len(rep.DLQ) != 1 {
		t.Fatalf("unknown 应产生 1 条死信：%+v", rep.DLQ)
	}
	q := NewDLQ()
	if added := EnqueueDLQ(q, rep); len(added) != 1 || q.OpenLen() != 1 {
		t.Fatalf("死信入队失败：%d", len(added))
	}
	if n := q.Purge(); n != 0 || q.OpenLen() != 1 {
		t.Fatal("人工处理前死信必须受保护，Purge 不得删除")
	}

	// 对账任务识别该半完成状态，定位到具体 run/step。
	ledger := Ledger{
		"debit": {Committed: false, Reverted: false, Effect: EffectUnknown},
	}
	findings := ReconcileWithDLQ(Reconcile(run.ID, ledger), q)
	if len(findings) != 1 || findings[0].Step != "debit" {
		t.Fatalf("对账应识别出 1 条 debit 半完成：%+v", findings)
	}

	// 人工处理后才可清理。
	if err := q.Resolve(q.Open()[0].ID, "核对银行流水后手工退款"); err != nil {
		t.Fatal(err)
	}
	if n := q.Purge(); n != 1 || q.Len() != 0 {
		t.Fatalf("处理后 Purge 应清空，n=%d len=%d", n, q.Len())
	}
}

// TestPostmortemRatios 门面级别的复盘占比核对。
func TestPostmortemRatios(t *testing.T) {
	legacy, _ := SimulateLegacy(PostmortemScenarios())
	fixed, q, _ := SimulateFixed(PostmortemScenarios())
	if legacy.InconsistencyRatio() != 22.0 {
		t.Fatalf("旧策略不一致占比应为 22%%，实为 %.1f%%", legacy.InconsistencyRatio())
	}
	if fixed.InconsistencyRatio() != 0 || fixed.SilentHalfDone != 0 {
		t.Fatalf("新策略不一致与静默半完成应为 0：%+v", fixed)
	}
	if q.OpenLen() != 40 || fixed.Coverage() != 100 {
		t.Fatalf("40 条无法判定应全部入死信且对账全覆盖：open=%d cov=%.0f%%",
			q.OpenLen(), fixed.Coverage())
	}
}
