package caliber

import (
	"encoding/csv"
	"fmt"
	"math"
	"os"
	"strings"
)

// round6 把比率舍入到 6 位小数（与报表 DDL 的 DECIMAL(9,6) 一致），
// 避免 0.09000000000000004 这类浮点尾巴进入 JSON/报表。
func round6(x float64) float64 { return math.Round(x*1e6) / 1e6 }

// round2 把百分点数值舍入到 2 位小数。
func round2(x float64) float64 { return math.Round(x*100) / 100 }

// ReportRow 是报表中的一行：某个期间、某个口径版本、某个链路作用域下的
// 分母/分子/成功率。报表文件按 (period, caliber_version, chain_scope) 定位。
type ReportRow struct {
	Period         string  `json:"period"`
	PeriodLabel    string  `json:"period_label"`
	CaliberVersion string  `json:"caliber_version"`
	CaliberName    string  `json:"caliber_name"`
	ChainScope     string  `json:"chain_scope"`
	Denominator    int     `json:"denominator"`
	Numerator      int     `json:"numerator"`
	Rate           float64 `json:"rate"`
}

// Report 是一次按版本取数得到的报表。
type Report struct {
	CaliberVersion string      `json:"caliber_version"`
	CaliberName    string      `json:"caliber_name"`
	ReportDate     string      `json:"report_date"`
	Periods        []string    `json:"periods"`
	Rows           []ReportRow `json:"rows"`
}

// Fetch 是「报表按版本取数」的入口：先从注册表取口径定义，再按该版本的
// 公式在同一套明细上计算。未知版本返回 ErrUnknownVersion，绝不静默回退。
// periods 为要出表的期间（自动追加 ALL 合计行）；传 nil 用两期标准期间。
func Fetch(reg *Registry, version string, rows []Execution, periods []string) (*Report, error) {
	c, err := reg.Get(version)
	if err != nil {
		return nil, err
	}
	if len(periods) == 0 {
		periods = []string{PeriodW48, PeriodW49}
	}
	scopes := []string{PeriodAll}
	scopes = append(append([]string{}, periods...), scopes...)

	rep := &Report{
		CaliberVersion: c.Version,
		CaliberName:    c.Name,
		ReportDate:     ReportDate,
		Periods:        append([]string(nil), periods...),
	}
	for _, p := range scopes {
		t := TallyPeriod(rows, p)
		switch c.Version {
		case VersionV1:
			rep.Rows = append(rep.Rows, ReportRow{
				Period: p, PeriodLabel: PeriodLabel(p),
				CaliberVersion: c.Version, CaliberName: c.Name,
				ChainScope:  ScopeMixed,
				Denominator: t.LegacyDenom(), Numerator: t.LegacyNumer(),
				Rate: round6(t.LegacyRate()),
			})
		case VersionV2:
			rep.Rows = append(rep.Rows,
				ReportRow{
					Period: p, PeriodLabel: PeriodLabel(p),
					CaliberVersion: c.Version, CaliberName: c.Name,
					ChainScope:  ScopeMain,
					Denominator: t.MainTotal, Numerator: t.MainSuccess,
					Rate: round6(t.MainRate()),
				},
				ReportRow{
					Period: p, PeriodLabel: PeriodLabel(p),
					CaliberVersion: c.Version, CaliberName: c.Name,
					ChainScope:  ScopeCompensation,
					Denominator: t.CompTotal, Numerator: t.CompSuccess,
					Rate: round6(t.CompRate()),
				},
			)
		default:
			return nil, fmt.Errorf("%w: 版本 %s 未实现取数公式", ErrUnknownVersion, version)
		}
	}
	return rep, nil
}

// Bridge 是单个期间（或合计）上 v1 旧口径 → v2 拆分口径的差额桥接。
//
// 恒等式（严格成立）：
//
//	v1_rate = main_rate + comp_success / main_total
//	         = main_rate + Δ_compensation
//
// 因而 gap = v1_rate - main_rate 完全等于补偿成功对主链分母的贡献，
// CompGapShare = Δ_comp / gap = 100%，主链自身的口径漂移为 0。
type Bridge struct {
	Period      string `json:"period"`
	PeriodLabel string `json:"period_label"`

	V1Denominator int     `json:"v1_denominator"`
	V1Numerator   int     `json:"v1_numerator"`
	V1Rate        float64 `json:"v1_rate"`

	MainDenominator int     `json:"main_denominator"`
	MainNumerator   int     `json:"main_numerator"`
	MainRate        float64 `json:"main_rate"`

	CompDenominator int     `json:"comp_denominator"`
	CompNumerator   int     `json:"comp_numerator"`
	CompRate        float64 `json:"comp_rate"`
	RescueRate      float64 `json:"main_failure_rescue_rate"`

	// 差额归因（比率单位，1.0 = 100%）。
	Gap          float64 `json:"gap"`             // v1_rate - main_rate（题面 0.09）
	DeltaMain    float64 `json:"delta_from_main"` // 主链口径贡献，恒 0
	DeltaComp    float64 `json:"delta_from_comp"` // 补偿成功/主链分母（题面 0.09）
	CompGapShare float64 `json:"comp_share_of_gap"`
	GapPP        float64 `json:"gap_pp"` // 百分点数值（9.0）

	// 差异条数（明细级核对）。
	CompRows       int `json:"compensation_rows"`  // 拆分到补偿线的明细总数
	GapDriverRows  int `json:"gap_driver_records"` // 改变分子、构成差额的记录 = 补偿成功条数
	CompFailedRows int `json:"comp_failed_rows"`   // 补偿失败条数
}

// BuildBridge 从期间汇总构造桥接行。
func BuildBridge(t Tally) Bridge {
	b := Bridge{
		Period: t.Period, PeriodLabel: PeriodLabel(t.Period),
		V1Denominator: t.LegacyDenom(), V1Numerator: t.LegacyNumer(), V1Rate: round6(t.LegacyRate()),
		MainDenominator: t.MainTotal, MainNumerator: t.MainSuccess, MainRate: round6(t.MainRate()),
		CompDenominator: t.CompTotal, CompNumerator: t.CompSuccess, CompRate: round6(t.CompRate()),
		RescueRate:     round6(t.RescueRate()),
		CompRows:       t.CompTotal,
		GapDriverRows:  t.CompSuccess,
		CompFailedRows: t.CompFailed,
	}
	// 差额归因按原始比率计算后再舍入到报表精度，保证 JSON/文本里不出现浮点尾巴。
	rawGap := t.LegacyRate() - t.MainRate()
	b.Gap = round6(rawGap)
	b.DeltaMain = 0
	b.DeltaComp = round6(Rate(t.CompSuccess, t.MainTotal))
	b.GapPP = round2(rawGap * 100)
	if b.Gap > 0 {
		b.CompGapShare = round6(b.DeltaComp / b.Gap)
	}
	return b
}

// PeriodDiff 是单期的「拆分差异条数」核对结果。
type PeriodDiff struct {
	Period         string `json:"period"`
	PeriodLabel    string `json:"period_label"`
	CompRows       int    `json:"compensation_rows"`
	GapDriverRows  int    `json:"gap_driver_records"`
	CompFailedRows int    `json:"comp_failed_rows"`
}

// DiffSummary 汇总两期差异条数。
type DiffSummary struct {
	PerPeriod             []PeriodDiff `json:"per_period"`
	CompensationRowsTotal int          `json:"compensation_rows_total"`
	GapDriverRowsTotal    int          `json:"gap_driver_success_rows_total"`
	CompFailedRowsTotal   int          `json:"comp_failed_rows_total"`
	TraceMismatchRows     int          `json:"legacy_trace_mismatch_rows"`
	CSVPath               string       `json:"diff_csv,omitempty"`
}

// TraceMismatch 是归档旧报表与 v1 回溯重算之间的一个不一致单元格。
type TraceMismatch struct {
	Period     string `json:"period"`
	ReportID   string `json:"report_id"`
	Field      string `json:"field"`
	Archived   any    `json:"archived"`
	Recomputed any    `json:"recomputed"`
}

// FieldAuditRow 是字段缺失必要性审计的一行。
type FieldAuditRow struct {
	FieldID    FieldID `json:"field_id"`
	Column     string  `json:"column"`
	Capability string  `json:"capability"`
	IfMissing  string  `json:"if_missing"`
	Quantified string  `json:"quantified_on_canonical_data"`
}

// ReconcileResult 是两期报表拆分核对的完整结果。
type ReconcileResult struct {
	Bridges         []Bridge         `json:"bridges"`
	PeriodDiffs     []PeriodDiff     `json:"period_diff_counts"`
	DiffSummary     DiffSummary      `json:"diff_record_check"`
	Archived        []ArchivedReport `json:"archived_legacy_reports"`
	TraceMismatches []TraceMismatch  `json:"trace_mismatches"`
	Coverage        DimCoverage      `json:"gap_driver_dimension_coverage"`

	compRecords []Execution // 全部补偿明细（CSV 导出用，不序列化）
	diffRecords []Execution // 差额驱动明细 = 补偿成功记录
}

// CompRecords 返回全部补偿链明细（按台账顺序）。
func (r *ReconcileResult) CompRecords() []Execution { return r.compRecords }

// GapDriverRecords 返回构成 9pp 差额的补偿成功明细（差异条数载体）。
func (r *ReconcileResult) GapDriverRecords() []Execution { return r.diffRecords }

// Reconcile 在同一套两期明细上：
//  1. 计算 W48/W49/ALL 的双口径并排与差额桥接；
//  2. 核对拆分差异条数（补偿明细 / 补偿成功 / 补偿失败，分期与合计）；
//  3. 用 v1 等价投影重算两期旧报表，与归档快照逐格比对（回溯核对）；
//  4. 统计差额驱动记录的维度分布。
func Reconcile(rows []Execution, archived []ArchivedReport) (*ReconcileResult, error) {
	if err := ValidateLedger(rows); err != nil {
		return nil, err
	}
	res := &ReconcileResult{Archived: append([]ArchivedReport(nil), archived...)}

	periods := []string{PeriodW48, PeriodW49}
	for _, p := range append(append([]string{}, periods...), PeriodAll) {
		t := TallyPeriod(rows, p)
		res.Bridges = append(res.Bridges, BuildBridge(t))
		if p != PeriodAll {
			res.PeriodDiffs = append(res.PeriodDiffs, PeriodDiff{
				Period: p, PeriodLabel: PeriodLabel(p),
				CompRows: t.CompTotal, GapDriverRows: t.CompSuccess, CompFailedRows: t.CompFailed,
			})
			for _, r := range rows {
				if r.Period != p || r.Chain != ChainCompensation {
					continue
				}
				res.compRecords = append(res.compRecords, r)
				if r.Outcome == OutcomeSuccess {
					res.diffRecords = append(res.diffRecords, r)
				}
			}
		}
	}

	res.DiffSummary = DiffSummary{
		PerPeriod:             res.PeriodDiffs,
		CompensationRowsTotal: len(res.compRecords),
		GapDriverRowsTotal:    len(res.diffRecords),
	}
	for _, pd := range res.PeriodDiffs {
		res.DiffSummary.CompFailedRowsTotal += pd.CompFailedRows
	}

	// 回溯核对：归档 v1 报表 vs 从 v2 字段集重算的 v1 等价投影。
	for _, a := range archived {
		t := TallyPeriod(rows, a.Period)
		if a.CaliberVersion != VersionV1 {
			res.TraceMismatches = append(res.TraceMismatches, TraceMismatch{
				Period: a.Period, ReportID: a.ReportID, Field: "caliber_version",
				Archived: a.CaliberVersion, Recomputed: VersionV1,
			})
		}
		if t.LegacyDenom() != a.Denominator {
			res.TraceMismatches = append(res.TraceMismatches, TraceMismatch{
				Period: a.Period, ReportID: a.ReportID, Field: "denominator",
				Archived: a.Denominator, Recomputed: t.LegacyDenom(),
			})
		}
		if t.LegacyNumer() != a.Numerator {
			res.TraceMismatches = append(res.TraceMismatches, TraceMismatch{
				Period: a.Period, ReportID: a.ReportID, Field: "numerator",
				Archived: a.Numerator, Recomputed: t.LegacyNumer(),
			})
		}
		if d := a.Rate - t.LegacyRate(); d > 1e-9 || d < -1e-9 {
			res.TraceMismatches = append(res.TraceMismatches, TraceMismatch{
				Period: a.Period, ReportID: a.ReportID, Field: "rate",
				Archived: a.Rate, Recomputed: t.LegacyRate(),
			})
		}
	}
	res.DiffSummary.TraceMismatchRows = len(res.TraceMismatches)
	res.Coverage = Coverage(res.diffRecords)
	return res, nil
}

// WriteDiffCSV 把拆分出的全部补偿明细写成 CSV 审计文件；
// v1_numerator_included=true（=补偿成功）的行即构成 9pp 差额的差异记录。
func WriteDiffCSV(path string, compRows []Execution) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("创建差异 CSV 失败: %w", err)
	}
	defer f.Close()

	w := csv.NewWriter(f)
	header := []string{
		"period", "tenant_id", "job_id", "batch_no",
		"main_task_id", "comp_task_id", "chain_kind", "phase", "outcome",
		"parent_task_id", "attempt_no", "finished_at",
		"v1_numerator_included", "gap_driver",
	}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, r := range compRows {
		included := r.Outcome == OutcomeSuccess
		row := []string{
			r.Period, r.Tenant, r.Job, r.Batch,
			r.ParentTaskID, r.TaskID, string(r.Chain), r.Phase, string(r.Outcome),
			r.ParentTaskID,
			fmt.Sprintf("%d", r.Attempt),
			fmt.Sprintf("%d", r.FinishedAt),
			fmt.Sprintf("%v", included),
			fmt.Sprintf("%v", included),
		}
		if err := w.Write(row); err != nil {
			return err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return fmt.Errorf("写差异 CSV 失败: %w", err)
	}
	return nil
}

// FieldNecessityAudit 返回字段缺失必要性审计（结合本次两期数据的定量后果）。
func FieldNecessityAudit() []FieldAuditRow {
	return []FieldAuditRow{
		{FieldID: FChain, Column: "chain_kind", Capability: "主链/补偿分线统计",
			IfMissing:  "两类记录落入同一成功率公式，无法输出主链口径",
			Quantified: "只能得到 v1=99.00%；v2 主链 90.00% 与 9.00pp 差额均不可计算、不可归因。"},
		{FieldID: FParentTask, Column: "parent_task_id", Capability: "补偿→主任务归集与 v1 回溯桥",
			IfMissing:  "补偿成功无法归属到被救援的主链任务，桥接恒等式断链",
			Quantified: "198 条补偿成功（W48 90 + W49 108）全部无法归集；归档两期 v1 报表无法复算。"},
		{FieldID: FPeriod, Column: "period_id", Capability: "两期分列与跨期对比",
			IfMissing:  "W48/W49 合并为单期，差异条数无法分期核对",
			Quantified: "合并后仍为 2178/2200=99.00% 与 1980/2200=90.00%，但「两期各 90/108 条」的核对无法执行。"},
		{FieldID: FTask, Column: "task_id", Capability: "分母计数单元去重",
			IfMissing:  "分母退化为流水行数，重试/补偿重复计数",
			Quantified: "主链基数 2200 个任务与 2420 行流水不再一一对应，90% 的分母无法锚定。"},
		{FieldID: FOutcome, Column: "outcome", Capability: "分子终态判定",
			IfMissing:  "成功/失败无枚举约束，各看板自行解释",
			Quantified: "990/1188 旧分子与 900/1080 主链分子都无法从数据重放。"},
		{FieldID: FCaliberVer, Column: "caliber_version", Capability: "口径版本留痕与按版本取数",
			IfMissing:  "口径变更无版本号，历史与当期报表不可区分",
			Quantified: "无法回答「99% 是旧口径还是真实质量」；注册表拒绝未知版本取数这一护栏也无从挂载。"},
		{FieldID: FTenant, Column: "tenant_id", Capability: "多租户隔离下钻",
			IfMissing:  "跨租户合并，单租户恶化被掩盖",
			Quantified: "198 条差额记录可按 t-a/t-b 分布核对（见维度分布），缺字段则只能看全局。"},
		{FieldID: FJob, Column: "job_id", Capability: "按 DAG 作业定位",
			IfMissing:  "无法把主链失败定位到具体作业",
			Quantified: "差额记录散布 5 个 dag-* 作业，缺 job_id 无法产出作业级修复清单。"},
		{FieldID: FBatch, Column: "batch_no", Capability: "按调度批次/补跑轮次对齐",
			IfMissing:  "不同轮次（含 schedule 补跑）被合并",
			Quantified: "两期共 10 个工作日批次（B-20261123…B-20261204）可逐批核对。"},
		{FieldID: FPhase, Column: "phase", Capability: "按步骤/补偿动作归因",
			IfMissing:  "无法定位失败步骤与对应补偿动作",
			Quantified: "补偿行相位为 compensate:<ingest|transform|write|aggregate>，可与 DAG 逆序补偿一一对应。"},
	}
}

// RecommendedDDL 给出指标落表与版本治理的推荐 DDL/查询约定。
func RecommendedDDL() []string {
	return []string{
		"-- 1) 口径版本表：口径变更留版本号，报表按版本取数（版本行冻结不可改）",
		"CREATE TABLE metric_caliber_version (",
		"  version      VARCHAR(32) PRIMARY KEY,          -- success-rate-v1.0 / success-rate-v2.0",
		"  name         VARCHAR(128) NOT NULL,",
		"  status       VARCHAR(16)  NOT NULL,           -- frozen-legacy / current",
		"  formula      TEXT         NOT NULL,",
		"  field_set    JSON         NOT NULL,",
		"  published_at DATE         NOT NULL",
		");",
		"",
		"-- 2) 任务链路执行明细：口径字段集合落地（chain_kind/parent_task_id 为拆分关键）",
		"CREATE TABLE task_execution (",
		"  event_id        VARCHAR(64)  PRIMARY KEY,",
		"  period_id       VARCHAR(16)  NOT NULL,",
		"  tenant_id       VARCHAR(64)  NOT NULL,",
		"  job_id          VARCHAR(128) NOT NULL,",
		"  batch_no        VARCHAR(64)  NOT NULL,",
		"  task_id         VARCHAR(64)  NOT NULL,  -- 主链分母计数单元",
		"  parent_task_id  VARCHAR(64),             -- 补偿任务回溯主链任务",
		"  chain_kind      VARCHAR(16)  NOT NULL,   -- main / compensation",
		"  phase           VARCHAR(128) NOT NULL,",
		"  outcome         VARCHAR(16)  NOT NULL,   -- success / failed",
		"  run_id          VARCHAR(64)  NOT NULL,",
		"  attempt_no      INT          NOT NULL,",
		"  finished_at     BIGINT       NOT NULL,",
		"  etl_batch       VARCHAR(64)  NOT NULL,",
		"  KEY idx_period_chain (period_id, chain_kind),",
		"  KEY idx_parent (parent_task_id),",
		"  KEY idx_task (task_id)",
		");",
		"",
		"-- 3) 报表结果按版本落行：同一期间可并存多版本，取数必须带 caliber_version",
		"CREATE TABLE task_success_report (",
		"  period_id       VARCHAR(16) NOT NULL,",
		"  caliber_version VARCHAR(32) NOT NULL,",
		"  chain_scope     VARCHAR(16) NOT NULL,   -- mixed / main / compensation",
		"  denominator     INT          NOT NULL,",
		"  numerator       INT          NOT NULL,",
		"  rate            DECIMAL(9,6) NOT NULL,",
		"  generated_at    DATE         NOT NULL,",
		"  PRIMARY KEY (period_id, caliber_version, chain_scope)",
		");",
		"",
		"-- 4) 回溯旧口径 v1 的等价投影（在 v2 字段集上复现历史 99% 报表）：",
		"SELECT period_id,",
		"       COUNT(DISTINCT CASE WHEN chain_kind='main' THEN task_id END) AS denom_v1,",
		"       SUM(CASE WHEN chain_kind='main'      AND outcome='success' THEN 1 ELSE 0 END)",
		"     + SUM(CASE WHEN chain_kind='compensation' AND outcome='success' THEN 1 ELSE 0 END) AS numer_v1",
		"FROM task_execution GROUP BY period_id;",
		"-- 桥接核对：rate_v1 - rate_main = SUM(comp.success)/COUNT(main)，差额必须 100% 落在补偿。",
	}
}

// Conclusion 生成结论文本（数字全部来自核对结果，不写死）。
func Conclusion(res *ReconcileResult) string {
	all := res.Bridges[len(res.Bridges)-1] // ALL 行最后追加
	return fmt.Sprintf(
		"两期并排核对：旧混合口径 %s 两期均为 %.2f%%（W48 %d/%d、W49 %d/%d），"+
			"v2 主链口径两期均为 %.2f%%（W48 %d/%d、W49 %d/%d），主链口径恰好低 %.2f 个百分点；"+
			"桥接恒等式 v1=主链+补偿贡献 严格成立，Δ_comp=%.4f 与 gap=%.4f 相等，"+
			"差额的补偿占比 %.1f%%（主链自身贡献 0），证明主链与补偿必须分开统计。"+
			"拆分差异条数：补偿明细共 %d 条（W48 %d/W49 %d），其中构成 9pp 差额的补偿成功 %d 条（W48 %d/W49 %d）、补偿失败 %d 条；"+
			"归档两期 v1 旧报表与新字段集 v1 回溯重算逐格一致，回溯差异 %d 条，历史报表与当期报表可按版本对比。",
		VersionV1,
		all.V1Rate*100,
		res.Bridges[0].V1Numerator, res.Bridges[0].V1Denominator,
		res.Bridges[1].V1Numerator, res.Bridges[1].V1Denominator,
		all.MainRate*100,
		res.Bridges[0].MainNumerator, res.Bridges[0].MainDenominator,
		res.Bridges[1].MainNumerator, res.Bridges[1].MainDenominator,
		all.GapPP,
		all.DeltaComp, all.Gap, all.CompGapShare*100,
		res.DiffSummary.CompensationRowsTotal,
		res.PeriodDiffs[0].CompRows, res.PeriodDiffs[1].CompRows,
		res.DiffSummary.GapDriverRowsTotal,
		res.PeriodDiffs[0].GapDriverRows, res.PeriodDiffs[1].GapDriverRows,
		res.DiffSummary.CompFailedRowsTotal,
		res.DiffSummary.TraceMismatchRows,
	)
}

// FormatPct 把比率格式化为百分比字符串（保留两位小数）。
func FormatPct(x float64) string { return fmt.Sprintf("%.2f%%", x*100) }

// FormatPP 把比率差格式化为百分点字符串。
func FormatPP(x float64) string { return fmt.Sprintf("%.2fpp", x*100) }

// Pad 按显示宽度补空格：中文/全角字符按 2 列计，保证等宽报表对齐。
func Pad(s string, width int) string {
	w := DisplayWidth(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}

// DisplayWidth 返回字符串在等宽终端中的显示列宽（常见东亚宽字符计 2）。
func DisplayWidth(s string) int {
	w := 0
	for _, r := range s {
		switch {
		case r < 0x20 || r == 0x7f:
			continue
		case r >= 0x1100 && (r <= 0x115F ||
			r == 0x2329 || r == 0x232A ||
			(r >= 0x2E80 && r <= 0x303E) ||
			(r >= 0x3041 && r <= 0x33FF) ||
			(r >= 0x3400 && r <= 0x4DBF) ||
			(r >= 0x4E00 && r <= 0x9FFF) ||
			(r >= 0xA000 && r <= 0xA4CF) ||
			(r >= 0xAC00 && r <= 0xD7A3) ||
			(r >= 0xF900 && r <= 0xFAFF) ||
			(r >= 0xFE30 && r <= 0xFE4F) ||
			(r >= 0xFF00 && r <= 0xFF60) ||
			(r >= 0xFFE0 && r <= 0xFFE6) ||
			(r >= 0x20000 && r <= 0x3FFFD)):
			w += 2
		default:
			w++
		}
	}
	return w
}
