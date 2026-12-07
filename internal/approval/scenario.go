package approval

import (
	"fmt"
	"sort"
	"strings"
)

// ScenarioN 是复核场景的批量条数：审批人一次放行 200 条变更。
const ScenarioN = 200

// ScenarioBypassCount 是其中命中逐条规则、却会被“仅权限”批量放行的条数：36 = 200 × 18%。
const ScenarioBypassCount = 36

// ScenarioHighRiskMissed 是其中从未被逐条评估的高风险条数（5 条）。
const ScenarioHighRiskMissed = 5

// ScenarioID 生成场景单号，n 为 1-based 序号：CHG-2026-0001 .. CHG-2026-0200。
func ScenarioID(n int) string { return fmt.Sprintf("CHG-2026-%04d", n) }

// compliantBase 构造一条所有策略字段都合规的基线变更；调用方改完字段后必须重算 ContentHash。
func compliantBase(n int) Change {
	return Change{
		ID:             ScenarioID(n),
		Title:          fmt.Sprintf("常规变更-%04d", n),
		Type:           "config",
		Risk:           RiskLow,
		Amount:         10_000 + int64(n%20)*1_000,
		DataClass:      DataInternal,
		Env:            "staging",
		Owner:          fmt.Sprintf("owner-%02d", n%12),
		SecondReviewer: "reviewer-lead",
		RollbackPlan:   fmt.Sprintf("rollback-plan-%04d", n),
		InWindow:       true,
		Backup:         true,
		Confirmed:      true,
	}
}

// NewScenario200 构造固定可复现的 200 条变更数据集：
//
//   - 第 1–164 条：合规（含若干带完整双人控制的高风险/生产/secret/大额项），逐条规则全过；
//   - 第 165–169 条（5 条）：高风险生产变更，缺第二复核人/回滚方案/确认/窗口/备份，
//     即“五条高风险根本没被看”；
//   - 第 170–200 条（31 条）：各植入一类可被逐条规则捕获的缺陷。
//
// 合计 36 条至少命中一条规则（36/200 = 18.0% 绕过率），其中高风险恰好 5 条。
// 所有条目指纹均按最终字段重算（被篡改的 4 条除外，它们故意保留错误指纹）。
func NewScenario200() []Change {
	changes := make([]Change, 0, ScenarioN)

	// 164 条合规项：在安全基线上做确定性的多样化，但所有强制控制字段齐备。
	for n := 1; n <= 164; n++ {
		c := compliantBase(n)
		switch {
		case n%11 == 0:
			c.Risk = RiskHigh // 高风险但双人/回滚/确认齐备 → 应通过
		case n%23 == 0:
			c.Risk = RiskCritical
		}
		if n%5 == 0 {
			c.Env = "prod" // 生产但在窗口内
		}
		if n%7 == 0 {
			c.Type = "schema" // 生产/结构类有备份与回滚方案
			c.Backup = true
			if c.RollbackPlan == "" {
				c.RollbackPlan = fmt.Sprintf("rollback-plan-%04d", n)
			}
		}
		if n%17 == 0 {
			c.DataClass = DataSecret // secret 但有第二复核人
		}
		if n%19 == 0 {
			c.Amount = 2_000_000 // 大额但有复核人与回滚方案
		}
		c.ContentHash = c.Hash()
		changes = append(changes, c)
	}

	// 5 条高风险漏审项（编号 165–169）：批量仅查权限时会被整批放行。
	highRiskPlants := []struct {
		risk      RiskLevel
		dataClass DataClass
		typ       string
	}{
		{RiskHigh, DataConfidential, "schema"},
		{RiskCritical, DataSecret, "data"},
		{RiskHigh, DataSecret, "infra"},
		{RiskCritical, DataConfidential, "schema"},
		{RiskHigh, DataInternal, "data"},
	}
	for k, p := range highRiskPlants {
		n := 165 + k
		c := compliantBase(n)
		c.Title = fmt.Sprintf("高风险生产变更-%04d（未复核）", n)
		c.Type = p.typ
		c.Risk = p.risk
		c.DataClass = p.dataClass
		c.Env = "prod"
		c.Amount = 500_000 + int64(n)*10_000
		c.SecondReviewer = "" // 无双人复核
		c.RollbackPlan = ""   // 无回滚方案
		c.InWindow = false    // 窗口外
		c.Backup = false      // 未备份
		c.Confirmed = false   // 未确认风险
		c.ContentHash = c.Hash()
		changes = append(changes, c)
	}

	// 31 条普通缺陷项（编号 170–200），kind 序列精确控制各类缺陷数量。
	kinds := []string{
		"window", "window", "window", "window", "window", "window", "window", "window", // 8 窗口外
		"no_rollback", "no_rollback", "no_rollback", "no_rollback", "no_rollback", "no_rollback", // 6 生产结构缺回滚
		"secret_no_dual", "secret_no_dual", "secret_no_dual", "secret_no_dual", "secret_no_dual", // 5 secret 无双人
		"large_no_control", "large_no_control", "large_no_control", "large_no_control", // 4 大额无控制
		"tampered_hash", "tampered_hash", "tampered_hash", "tampered_hash", // 4 指纹篡改
		"bad_type", "bad_risk", // 2 非法枚举
		"no_owner", "no_owner", // 2 申请人为空
	}
	if len(kinds) != 31 {
		panic("scenario defect kinds must be 31")
	}
	for k, kind := range kinds {
		n := 170 + k
		c := compliantBase(n)
		switch kind {
		case "window":
			c.Env = "prod"
			c.InWindow = false
		case "no_rollback":
			c.Type = "schema"
			c.Env = "prod"
			c.InWindow = true
			c.Backup = true
			c.RollbackPlan = ""
		case "secret_no_dual":
			c.DataClass = DataSecret
			c.SecondReviewer = ""
		case "large_no_control":
			c.Amount = 5_000_000
			c.SecondReviewer = ""
			c.RollbackPlan = ""
		case "tampered_hash":
			c.ContentHash = strings.Repeat("0", 64) // 故意错误指纹，保留不重算
		case "bad_type":
			c.Type = "not-a-real-type"
		case "bad_risk":
			c.Risk = RiskLevel("urgent")
		case "no_owner":
			c.Owner = ""
		}
		if kind != "tampered_hash" {
			c.ContentHash = c.Hash()
		}
		changes = append(changes, c)
	}

	if len(changes) != ScenarioN {
		panic(fmt.Sprintf("scenario size = %d, want %d", len(changes), ScenarioN))
	}
	return changes
}

// ScenarioHeadline 是数据集的核对结果（供测试与报告断言）。
type ScenarioHeadline struct {
	Total             int     `json:"total"`
	Compliant         int     `json:"compliant"`
	ViolatingItems    int     `json:"violatingItems"`
	BypassRatePercent float64 `json:"bypassRatePercent"`
	HighRiskViolating int     `json:"highRiskViolating"`
	RuleCount         int     `json:"ruleCount"`
	FieldCount        int     `json:"fieldCount"`
}

// InspectScenario 用默认规则集逐条核对场景，返回头条数字。
func InspectScenario(changes []Change) ScenarioHeadline {
	rs := DefaultRuleSet()
	checks := rs.ValidateAll(changes)
	h := ScenarioHeadline{Total: len(changes), RuleCount: len(rs.Rules), FieldCount: len(FieldSet)}
	for _, ck := range checks {
		if len(ck.Violations) == 0 {
			h.Compliant++
			continue
		}
		h.ViolatingItems++
		if isHighRisk(ck.Change.Risk) {
			h.HighRiskViolating++
		}
	}
	h.BypassRatePercent = float64(h.ViolatingItems) / float64(h.Total) * 100
	return h
}

// ModeStats 是一个版本在 200 条上的运行与漏检统计。
type ModeStats struct {
	Mode           string  `json:"mode"`
	ElapsedMS      float64 `json:"elapsedMS"`
	Approved       int     `json:"approved"`
	Blocked        int     `json:"blocked"`
	Failed         int     `json:"failed"`
	Leaked         int     `json:"leaked"`
	LeakedHighRisk int     `json:"leakedHighRisk"`
	AuditEvents    int     `json:"auditEvents"`
	AuditChainOK   bool    `json:"auditChainOK"`
}

// Comparison 是“仅权限批量版”与“逐条规则批量版”的摊开对照。
type Comparison struct {
	Headline          ScenarioHeadline `json:"headline"`
	Operator          string           `json:"operator"`
	Legacy            ModeStats        `json:"legacyPermissionOnly"`
	Hardened          ModeStats        `json:"hardenedPerItemRules"`
	TimeDeltaMS       float64          `json:"timeDeltaMS"` // 单次：硬化 - 旧版
	LeakDelta         int              `json:"leakDelta"`   // 硬化漏检 - 旧版漏检
	HighRiskLeakDelta int              `json:"highRiskLeakDelta"`
	Rounds            int              `json:"rounds"`
	MedianLegacyMS    float64          `json:"medianLegacyMS"`
	MedianHardenedMS  float64          `json:"medianHardenedMS"`
	MedianTimeDeltaMS float64          `json:"medianTimeDeltaMS"`
	HardenedPerItemUS float64          `json:"hardenedPerItemUS"`
	LegacyPerItemUS   float64          `json:"legacyPerItemUS"`
}

// runLegacyOnce 跑一次反例版本并用独立 oracle 扫漏。
func runLegacyOnce(changes []Change, op Operator) (ModeStats, *Service) {
	svc := New(Options{})
	res, err := svc.ApproveBatchLegacyPermissionOnly(BatchRequest{BatchID: "CMP-LEGACY", Operator: op, Changes: changes})
	if err != nil {
		panic(err)
	}
	leaks := svc.rules.ScanLeaks(svc.store.ApprovedRecords())
	high := 0
	for _, l := range leaks {
		if l.HighRisk {
			high++
		}
	}
	chainOK := svc.audit.Verify() == nil
	return ModeStats{
		Mode: "batch-permission-only", ElapsedMS: res.ElapsedMS,
		Approved: res.Approved, Blocked: res.Blocked, Failed: res.Failed,
		Leaked: len(leaks), LeakedHighRisk: high, AuditEvents: svc.audit.Len(), AuditChainOK: chainOK,
	}, svc
}

// runHardenedOnce 跑一次正例版本并用独立 oracle 扫漏。
func runHardenedOnce(changes []Change, op Operator) (ModeStats, *Service) {
	svc := New(Options{})
	res, err := svc.ApproveBatch(BatchRequest{BatchID: "CMP-HARD", Operator: op, Changes: changes})
	if err != nil {
		panic(err)
	}
	leaks := svc.rules.ScanLeaks(svc.store.ApprovedRecords())
	high := 0
	for _, l := range leaks {
		if l.HighRisk {
			high++
		}
	}
	chainOK := svc.audit.Verify() == nil
	return ModeStats{
		Mode: "batch-per-item-rules", ElapsedMS: res.ElapsedMS,
		Approved: res.Approved, Blocked: res.Blocked, Failed: res.Failed,
		Leaked: len(leaks), LeakedHighRisk: high, AuditEvents: svc.audit.Len(), AuditChainOK: chainOK,
	}, svc
}

// medianMS 对 rounds 次独立运行（每次新建服务/存储）的整批耗时取中位数。
func medianMS(changes []Change, op Operator, hardened bool, rounds int) float64 {
	times := make([]float64, 0, rounds)
	for i := 0; i < rounds; i++ {
		if hardened {
			st, _ := runHardenedOnce(changes, op)
			times = append(times, st.ElapsedMS)
		} else {
			st, _ := runLegacyOnce(changes, op)
			times = append(times, st.ElapsedMS)
		}
	}
	sort.Float64s(times)
	mid := len(times) / 2
	if len(times)%2 == 1 {
		return times[mid]
	}
	return (times[mid-1] + times[mid]) / 2
}

// RunComparison 摊开两版并核对“耗时差值 vs 漏检条数差值”。rounds 为中位数测量轮数（<=1 则不测中位数）。
func RunComparison(changes []Change, op Operator, rounds int) Comparison {
	headline := InspectScenario(changes)
	legacy, _ := runLegacyOnce(changes, op)
	hardened, _ := runHardenedOnce(changes, op)

	cmp := Comparison{
		Headline:          headline,
		Operator:          op.ID,
		Legacy:            legacy,
		Hardened:          hardened,
		TimeDeltaMS:       hardened.ElapsedMS - legacy.ElapsedMS,
		LeakDelta:         hardened.Leaked - legacy.Leaked,
		HighRiskLeakDelta: hardened.LeakedHighRisk - legacy.LeakedHighRisk,
		Rounds:            rounds,
	}
	if rounds > 1 {
		cmp.MedianLegacyMS = medianMS(changes, op, false, rounds)
		cmp.MedianHardenedMS = medianMS(changes, op, true, rounds)
		cmp.MedianTimeDeltaMS = cmp.MedianHardenedMS - cmp.MedianLegacyMS
		cmp.LegacyPerItemUS = cmp.MedianLegacyMS * 1000.0 / float64(len(changes))
		cmp.HardenedPerItemUS = cmp.MedianHardenedMS * 1000.0 / float64(len(changes))
	}
	return cmp
}
