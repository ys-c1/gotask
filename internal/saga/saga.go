// Package saga 用一个三步业务流（下单→扣款→发货）对照两种补偿策略：
//
//	旧策略：补偿只遍历已完成步骤，失败步无回查入口（事故现场）；
//	新策略：失败步先回查副作用再决定补偿，无法认领进死信队列，对账任务兜底识别。
//
// 场景配额固定、不使用随机数，结果可逐次复现。
package saga

import (
	"errors"

	"gotask/internal/dag"
	"gotask/internal/dlq"
	"gotask/internal/model"
	"gotask/internal/reconcile"
)

// 失败步扣款的真实副作用形态。
const (
	// FailAbsent 调用在生效前失败，钱没扣。
	FailAbsent = "absent"
	// FailPresent 调用实际已扣款但响应丢失，账面记失败、钱已出账——半完成。
	FailPresent = "present"
	// FailUnknown 超时等场景，回查无法判定钱是否扣了。
	FailUnknown = "unknown"
)

// 场景配额，合计 1000。Present=220 对应事故复盘的 22.0% 账实不一致。
const (
	QuotaSuccess     = 600
	QuotaFailAbsent  = 140
	QuotaFailPresent = 220
	QuotaFailUnknown = 40
)

var errDebit = errors.New("扣款失败")

// Scenario 是一次执行的剧本。
type Scenario struct {
	ID          int
	AllOK       bool   // 全程成功
	DebitEffect string // 失败时扣款副作用的真实形态
}

// Metrics 是一种策略跑完 1000 个场景后的账面指标。
// 死信队列深度不在此冗余记录，以 dlq.Queue.OpenLen() 为唯一口径。
type Metrics struct {
	Runs              int
	HalfDone          int // 可证明的账实不一致（外部 present 且未回滚）
	Ambiguous         int // 状态无法判定
	ReconcileFindings int // 对账任务能识别出的条目
	// 运行时无人认领、只能靠事后翻单发现的半完成数。
	SilentHalfDone int
}

// InconsistencyRatio 账实不一致占比，千分比用整数表达不直观，返回百分数的千分位值。
func (m Metrics) InconsistencyRatio() float64 {
	if m.Runs == 0 {
		return 0
	}
	return float64(m.HalfDone) / float64(m.Runs) * 100
}

// ManualRatio 需要人工介入的占比（半完成 + 无法判定）。
func (m Metrics) ManualRatio() float64 {
	if m.Runs == 0 {
		return 0
	}
	return float64(m.HalfDone+m.Ambiguous) / float64(m.Runs) * 100
}

// Coverage 对账任务对真实待人工条目的识别覆盖率。
func (m Metrics) Coverage() float64 {
	need := m.HalfDone + m.Ambiguous
	if need == 0 {
		return 100
	}
	found := m.ReconcileFindings
	if found > need {
		found = need
	}
	return float64(found) / float64(need) * 100
}

// Scenarios 按固定配额生成 1000 个场景。
func Scenarios() []Scenario {
	out := make([]Scenario, 0, 1000)
	id := 0
	for i := 0; i < QuotaSuccess; i++ {
		id++
		out = append(out, Scenario{ID: id, AllOK: true})
	}
	for _, eff := range []string{FailAbsent, FailPresent, FailUnknown} {
		n := map[string]int{FailAbsent: QuotaFailAbsent, FailPresent: QuotaFailPresent, FailUnknown: QuotaFailUnknown}[eff]
		for i := 0; i < n; i++ {
			id++
			out = append(out, Scenario{ID: id, DebitEffect: eff})
		}
	}
	return out
}

// sideEffects 记录一个场景内外部系统的真实状态。
type sideEffects struct {
	orderCreated bool
	moneyDebited bool
	shipped      bool
}

// buildGraph 按场景建图，闭包直接操作真实副作用表。
func buildGraph(sc Scenario) (*dag.Graph, *sideEffects) {
	st := &sideEffects{}
	g := dag.New()

	_ = g.Add(model.Step{
		Name: "order",
		Fn: func() error {
			st.orderCreated = true
			return nil
		},
		Comp: func() error {
			st.orderCreated = false
			return nil
		},
		Check: func() (string, error) {
			if st.orderCreated {
				return model.EffectPresent, nil
			}
			return model.EffectAbsent, nil
		},
	})

	_ = g.Add(model.Step{
		Name: "debit",
		Deps: []string{"order"},
		Fn: func() error {
			if sc.AllOK {
				st.moneyDebited = true
				return nil
			}
			// 失败场景：副作用形态由剧本决定，模拟调用边界的不确定性。
			switch sc.DebitEffect {
			case FailPresent, FailUnknown:
				st.moneyDebited = true // 钱实际已扣
			}
			return errDebit
		},
		Comp: func() error {
			st.moneyDebited = false // 退款
			return nil
		},
		Check: func() (string, error) {
			if sc.AllOK {
				if st.moneyDebited {
					return model.EffectPresent, nil
				}
				return model.EffectAbsent, nil
			}
			switch sc.DebitEffect {
			case FailAbsent:
				return model.EffectAbsent, nil
			case FailPresent:
				if st.moneyDebited {
					return model.EffectPresent, nil
				}
				return model.EffectAbsent, nil
			case FailUnknown:
				return model.EffectUnknown, nil // 回查接口给不出确定结论
			}
			return model.EffectUnknown, nil
		},
	})

	_ = g.Add(model.Step{
		Name: "ship",
		Deps: []string{"debit"},
		Fn: func() error {
			st.shipped = true
			return nil
		},
		Comp: func() error {
			st.shipped = false
			return nil
		},
		Check: func() (string, error) {
			if st.shipped {
				return model.EffectPresent, nil
			}
			return model.EffectAbsent, nil
		},
	})
	return g, st
}

// SimulateLegacy 复现旧策略：只补偿 Done 列表，失败步无入口、无死信、运行时零认领。
func SimulateLegacy(scenarios []Scenario) (Metrics, []reconcile.Finding) {
	m := Metrics{Runs: len(scenarios)}
	var allFindings []reconcile.Finding
	for _, sc := range scenarios {
		g, st := buildGraph(sc)
		run, _ := g.Run(nil)
		run.ID = runID(sc)
		if run.Failed != "" {
			_ = g.Compensate(run.Done) // 旧逻辑：只逆序回滚已完成步
		}
		ledger := buildLegacyLedger(run, st, sc)
		allFindings = append(allFindings, reconcile.Reconcile(run.ID, ledger)...)
	}
	for _, f := range allFindings {
		switch f.Kind {
		case reconcile.FindingHalfDone:
			m.HalfDone++
			m.SilentHalfDone++ // 旧策略运行时没有任何认领机制
		case reconcile.FindingAmbiguous:
			m.Ambiguous++
		}
	}
	m.ReconcileFindings = len(allFindings)
	return m, allFindings
}

// SimulateFixed 跑新策略：失败步回查、补偿失败入死信、对账兜底。
func SimulateFixed(scenarios []Scenario) (Metrics, *dlq.Queue, []reconcile.Finding) {
	q := dlq.New()
	m := Metrics{Runs: len(scenarios)}
	var allFindings []reconcile.Finding
	for _, sc := range scenarios {
		g, st := buildGraph(sc)
		run, _ := g.Run(nil)
		run.ID = runID(sc)
		if run.Failed != "" {
			rep := g.CompensateRun(run)
			q.Enqueue(rep.DLQ)
		}
		ledger := buildFixedLedger(run, st, sc)
		allFindings = append(allFindings, reconcile.Reconcile(run.ID, ledger)...)
	}
	allFindings = reconcile.WithDLQ(allFindings, q)
	for _, f := range allFindings {
		switch f.Kind {
		case reconcile.FindingHalfDone:
			m.HalfDone++
		case reconcile.FindingAmbiguous:
			m.Ambiguous++
		}
	}
	m.ReconcileFindings = len(allFindings)
	return m, q, allFindings
}

// buildLegacyLedger 构造旧策略补偿后的账面：失败步扣款账面记未完成、未回滚。
func buildLegacyLedger(run *model.Run, st *sideEffects, sc Scenario) reconcile.Ledger {
	ledger := reconcile.Ledger{}
	ledger["order"] = reconcile.EffectRecord{
		Committed: contains(run.Done, "order"),
		Reverted:  contains(run.Done, "order") && !st.orderCreated,
		Effect:    effectOf(st.orderCreated),
	}
	if run.Failed == "debit" {
		// 账面：扣款失败 = 未提交；真实状态由剧本决定，旧逻辑对它什么都没做。
		ledger["debit"] = reconcile.EffectRecord{
			Committed: false,
			Reverted:  false,
			Effect:    debitEffectForLedger(sc, st),
		}
	} else {
		ledger["debit"] = reconcile.EffectRecord{
			Committed: true,
			Reverted:  !st.moneyDebited && !sc.AllOK,
			Effect:    effectOf(st.moneyDebited),
		}
	}
	if contains(run.Done, "ship") {
		ledger["ship"] = reconcile.EffectRecord{
			Committed: true,
			Reverted:  !st.shipped,
			Effect:    effectOf(st.shipped),
		}
	}
	return ledger
}

// buildFixedLedger 构造新策略补偿后的账面：回查驱动回滚，unknown 原样保留待人工。
func buildFixedLedger(run *model.Run, st *sideEffects, sc Scenario) reconcile.Ledger {
	ledger := reconcile.Ledger{}
	ledger["order"] = reconcile.EffectRecord{
		Committed: contains(run.Done, "order"),
		Reverted:  contains(run.Done, "order") && !st.orderCreated,
		Effect:    effectOf(st.orderCreated),
	}
	if run.Failed == "debit" {
		ledger["debit"] = reconcile.EffectRecord{
			Committed: false,
			Reverted:  !st.moneyDebited && sc.DebitEffect != FailUnknown,
			Effect:    debitEffectForLedger(sc, st),
		}
	} else {
		ledger["debit"] = reconcile.EffectRecord{
			Committed: true,
			Reverted:  false,
			Effect:    effectOf(st.moneyDebited),
		}
	}
	if contains(run.Done, "ship") {
		ledger["ship"] = reconcile.EffectRecord{
			Committed: true,
			Reverted:  !st.shipped,
			Effect:    effectOf(st.shipped),
		}
	}
	return ledger
}

func debitEffectForLedger(sc Scenario, st *sideEffects) string {
	if sc.DebitEffect == FailUnknown {
		return model.EffectUnknown
	}
	return effectOf(st.moneyDebited)
}

func effectOf(present bool) string {
	if present {
		return model.EffectPresent
	}
	return model.EffectAbsent
}

func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func runID(sc Scenario) string {
	return "run-" + itoa(sc.ID)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
