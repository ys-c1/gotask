package approval

import (
	"math"
	"testing"
)

// TestWithdrawGapExact 两版并排核对必须给出 27% 的缺口与正存储增量。
func TestWithdrawGapExact(t *testing.T) {
	rep, err := RunWithdrawGapCheck()
	if err != nil {
		t.Fatal(err)
	}
	if rep.CorpusSize != 100 || rep.WithdrawnChains != 54 || rep.CleanChains != 46 {
		t.Fatalf("语料构成不对: %+v", rep)
	}
	if rep.RetainedRecords != 800 {
		t.Fatalf("保留版记录应为 800，实为 %d", rep.RetainedRecords)
	}
	if rep.ClearedRecords != 584 {
		t.Fatalf("清空版记录应为 584，实为 %d", rep.ClearedRecords)
	}
	if rep.MissingRecords != 216 {
		t.Fatalf("缺口应为 216，实为 %d", rep.MissingRecords)
	}
	if math.Abs(rep.GapRatio-0.27) > 1e-12 {
		t.Fatalf("缺口占比应为 0.27，实为 %v", rep.GapRatio)
	}
	if rep.StorageDeltaBytes <= 0 {
		t.Fatalf("保留版存储增量应为正，实为 %d", rep.StorageDeltaBytes)
	}
	if rep.RetainedBytes != rep.ClearedBytes+rep.StorageDeltaBytes {
		t.Fatalf("存储增量不守恒: %+v", rep)
	}
}

// TestGapTraceabilityLoss 清空版丢失的每类必留记录都要挂上对应的审计问题。
func TestGapTraceabilityLoss(t *testing.T) {
	rep, err := RunWithdrawGapCheck()
	if err != nil {
		t.Fatal(err)
	}
	wantLost := []string{KindSubmit, KindApprove, KindDecision, KindTxAttach}
	for _, kind := range wantLost {
		if rep.MissingByKind[kind] != WithdrawnChains {
			t.Fatalf("%s 缺口应为 %d，实为 %d", kind, WithdrawnChains, rep.MissingByKind[kind])
		}
	}
	if len(rep.TraceabilityLoss) != len(wantLost) {
		t.Fatalf("可追溯性丢失项应为 %d，实为 %d: %+v", len(wantLost), len(rep.TraceabilityLoss), rep.TraceabilityLoss)
	}
	for _, rc := range rep.RuleCoverage {
		for _, kind := range wantLost {
			if rc.Kind == kind {
				if rc.Traceable {
					t.Fatalf("清空版不应还能追溯 %s", kind)
				}
				if rc.Retained == 0 {
					t.Fatalf("保留版 %s 记录不应为 0", kind)
				}
			}
		}
	}
	// 撤回、通知、事务失效与重提在两版都保留。
	for _, kind := range []string{KindWithdraw, KindNotify, KindTxWithdraw} {
		if rep.MissingByKind[kind] != 0 {
			t.Fatalf("%s 不应计入缺口: %+v", kind, rep.MissingByKind)
		}
	}
}

// TestGapIsolatesOnlyWithdrawPolicy 两版必须从同一初始状态起跑，唯一差异是撤回策略。
func TestGapIsolatesOnlyWithdrawPolicy(t *testing.T) {
	rep, err := CompareWithdrawGap(WithdrawCorpus)
	if err != nil {
		t.Fatal(err)
	}
	// 缺口恰好等于撤回链 × 每条链被清掉的 4 条记录（提交/审批/结论/挂事务）。
	if rep.MissingRecords != rep.WithdrawnChains*4 {
		t.Fatalf("缺口应只来自撤回轮次的 4 条记录: %+v", rep)
	}
}
