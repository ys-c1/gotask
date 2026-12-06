package saga

import (
	"testing"

	"gotask/internal/reconcile"
)

func TestScenarioQuota(t *testing.T) {
	sc := Scenarios()
	if len(sc) != 1000 {
		t.Fatalf("场景总数应为 1000，实为 %d", len(sc))
	}
	counts := map[string]int{}
	success := 0
	for _, s := range sc {
		if s.AllOK {
			success++
			continue
		}
		counts[s.DebitEffect]++
	}
	if success != QuotaSuccess || counts[FailAbsent] != QuotaFailAbsent ||
		counts[FailPresent] != QuotaFailPresent || counts[FailUnknown] != QuotaFailUnknown {
		t.Fatalf("场景配额不对：success=%d counts=%v", success, counts)
	}
}

// TestLegacyReproduces22Percent 复现事故：无回查版本账实不一致 22.0%，且运行时零认领。
func TestLegacyReproduces22Percent(t *testing.T) {
	m, findings := SimulateLegacy(Scenarios())
	if m.Runs != 1000 {
		t.Fatalf("应跑 1000 个场景，实为 %d", m.Runs)
	}
	if m.HalfDone != 220 {
		t.Fatalf("无回查版本半完成应为 220，实为 %d", m.HalfDone)
	}
	if got := m.InconsistencyRatio(); got != 22.0 {
		t.Fatalf("账实不一致占比应为 22.0%%，实为 %.2f%%", got)
	}
	if m.SilentHalfDone != 220 {
		t.Fatalf("旧策略运行时应无任何认领，静默半完成 %d", m.SilentHalfDone)
	}
	// 旧策略没有死信队列，这是构造事实：SimulateLegacy 不返回队列。
	// 事后对账仍能翻出全部问题——但那是人工翻单，不是运行时认领。
	if m.ReconcileFindings != 260 {
		t.Fatalf("对账应翻出 220 半完成 + 40 无法判定 = 260，实为 %d", m.ReconcileFindings)
	}
	for _, f := range findings {
		if f.Kind != reconcile.FindingHalfDone && f.Kind != reconcile.FindingAmbiguous {
			t.Fatalf("旧策略发现类型异常：%s", f.Kind)
		}
	}
}

// TestFixedEliminatesSilentHalfDone 修复后：可证明的半完成清零，
// 无法判定的 4% 进死信且对账 100% 识别，人工处理前不可清理。
func TestFixedEliminatesSilentHalfDone(t *testing.T) {
	m, q, findings := SimulateFixed(Scenarios())
	if m.HalfDone != 0 {
		t.Fatalf("回查版本可证明的账实不一致应为 0，实为 %d", m.HalfDone)
	}
	if m.InconsistencyRatio() != 0 {
		t.Fatalf("回查后不一致占比应为 0，实为 %.2f%%", m.InconsistencyRatio())
	}
	if m.SilentHalfDone != 0 {
		t.Fatalf("不得再有静默半完成，实为 %d", m.SilentHalfDone)
	}
	// 40 个无法判定场景全部进死信；对账以 ambiguous 形式呈现，WithDLQ 对同 run+step 去重。
	if q.OpenLen() != 40 || m.Ambiguous != 40 {
		t.Fatalf("40 个无法判定场景应全部进死信并被对账识别，q=%d ambiguous=%d", q.OpenLen(), m.Ambiguous)
	}
	// 每条死信都能在对账发现里按 run+step 找到对应项，没有只进队列、对账看不见的条目。
	index := map[string]bool{}
	for _, f := range findings {
		index[f.RunID+"/"+f.Step] = true
	}
	for _, e := range q.Open() {
		if !index[e.RunID+"/"+e.Step] {
			t.Fatalf("死信 %s/%s 未被对账任务识别", e.RunID, e.Step)
		}
	}
	// 对账覆盖率：40 条真实待人工项，对账任务全部识别。
	if cov := m.Coverage(); cov != 100 {
		t.Fatalf("对账覆盖率应为 100%%，实为 %.1f%%", cov)
	}
	if m.ReconcileFindings != 40 {
		t.Fatalf("对账发现应为 40 条（与死信一一对应），实为 %d", m.ReconcileFindings)
	}
	// 死信在人工处理前 Purge 不掉。
	if n := q.Purge(); n != 0 || q.OpenLen() != 40 {
		t.Fatalf("人工处理前 Purge 必须为 0 且条目保留，n=%d open=%d", n, q.OpenLen())
	}
	// 全部人工处理后才能清理。
	for _, e := range q.Open() {
		if err := q.Resolve(e.ID, "人工核对流水后处理"); err != nil {
			t.Fatal(err)
		}
	}
	if n := q.Purge(); n != 40 || q.Len() != 0 {
		t.Fatalf("处理后 Purge 应清空 40 条，n=%d len=%d", n, q.Len())
	}
	// 每条 finding 都能落到具体 run/step，不是笼统告警。
	for _, f := range findings {
		if f.RunID == "" || f.Step == "" {
			t.Fatalf("对账发现必须带 run/step 定位：%+v", f)
		}
	}
}

func TestFixedRevertsPresentAndCleansAbsent(t *testing.T) {
	// 定点验证：220 个 present 被回查后回滚，140 个 absent 判定干净。
	m, _, _ := SimulateFixed(Scenarios())
	// 220 present 回滚 + 对应已完成 order 步回滚，无半完成即说明全部正确处置。
	if m.HalfDone != 0 || m.Ambiguous != 40 {
		t.Fatalf("处置分布不对：%+v", m)
	}
	if m.ManualRatio() != 4.0 {
		t.Fatalf("需人工介入占比应只剩 4.0%%（无法判定项），实为 %.2f%%", m.ManualRatio())
	}
}
