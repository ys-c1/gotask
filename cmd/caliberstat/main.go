// Command caliberstat 确定性回放「任务队列成功率看板把补偿成功计入成功」事故，
// 并排核对旧混合口径 v1 与主链/补偿拆分口径 v2、两期报表的差异条数、
// v1 回溯一致性与口径版本取数，并导出文本报表、机器可读 JSON 与差异明细 CSV。
//
//	go run ./cmd/caliberstat
//	go run ./cmd/caliberstat -out artifacts/caliber_stats.json \
//	    -diff-csv artifacts/caliber_diff_records.csv > artifacts/caliber_report.txt
//	go run ./cmd/caliberstat -version success-rate-v2.0   # 演示报表按版本取数
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"gotask/internal/caliber"
)

type anchor struct {
	LegacyBoardRate   float64 `json:"legacy_board_rate"`
	MainChainRate     float64 `json:"main_chain_rate"`
	GapPP             float64 `json:"gap_pp"`
	CompGapShare      float64 `json:"compensation_share_of_gap"`
	LedgerRows        int     `json:"ledger_rows"`
	CompRows          int     `json:"compensation_rows"`
	GapDriverRows     int     `json:"gap_driver_rows"`
	TraceMismatchRows int     `json:"legacy_trace_mismatch_rows"`
	Statement         string  `json:"statement"`
}

type statsEnvelope struct {
	Tool             string                     `json:"tool"`
	ReportDate       string                     `json:"report_date"`
	Anchor           anchor                     `json:"anchor"`
	CaliberVersions  []caliber.Caliber          `json:"caliber_versions"`
	FieldSet         []caliber.FieldMeta        `json:"caliber_field_set"`
	FieldAudit       []caliber.FieldAuditRow    `json:"field_necessity_audit"`
	PeriodSpecs      []caliber.PeriodSpec       `json:"period_specs"`
	Reconciliation   *caliber.ReconcileResult   `json:"reconciliation"`
	ReportsByVersion map[string]*caliber.Report `json:"reports_by_version"`
	DDL              []string                   `json:"recommended_ddl"`
	Conclusion       string                     `json:"conclusion"`
}

func main() {
	outPath := flag.String("out", "", "把 JSON 统计报告写到该路径（默认只打印文本表）")
	diffCSV := flag.String("diff-csv", "", "把拆分出的补偿差异明细 CSV 写到该路径")
	version := flag.String("version", "", "只打印指定口径版本的取数报表（如 success-rate-v2.0）")
	flag.Parse()

	reg := caliber.NewRegistry()
	rows := caliber.Ledger()
	archived := caliber.ArchivedReports()
	res, err := caliber.Reconcile(rows, archived)
	if err != nil {
		fmt.Fprintln(os.Stderr, "核对失败：", err)
		os.Exit(1)
	}
	if *diffCSV != "" {
		if err := caliber.WriteDiffCSV(*diffCSV, res.CompRecords()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		res.DiffSummary.CSVPath = *diffCSV
		fmt.Fprintf(os.Stderr, "差异明细 CSV 已写入 %s（%d 条补偿记录）\n", *diffCSV, len(res.CompRecords()))
	}

	v1Report, err := caliber.Fetch(reg, caliber.VersionV1, rows, []string{caliber.PeriodW48, caliber.PeriodW49})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	v2Report, err := caliber.Fetch(reg, caliber.VersionV2, rows, []string{caliber.PeriodW48, caliber.PeriodW49})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	env := statsEnvelope{
		Tool:            "gotask cmd/caliberstat",
		ReportDate:      caliber.ReportDate,
		CaliberVersions: reg.History(),
		FieldSet:        caliber.FieldCatalog,
		FieldAudit:      caliber.FieldNecessityAudit(),
		PeriodSpecs:     caliber.CanonicalPeriods,
		Reconciliation:  res,
		ReportsByVersion: map[string]*caliber.Report{
			caliber.VersionV1: v1Report,
			caliber.VersionV2: v2Report,
		},
		DDL:        caliber.RecommendedDDL(),
		Conclusion: caliber.Conclusion(res),
		Anchor: anchor{
			LegacyBoardRate:   res.Bridges[2].V1Rate, // ALL 行
			MainChainRate:     res.Bridges[2].MainRate,
			GapPP:             res.Bridges[2].GapPP,
			CompGapShare:      res.Bridges[2].CompGapShare,
			LedgerRows:        len(rows),
			CompRows:          res.DiffSummary.CompensationRowsTotal,
			GapDriverRows:     res.DiffSummary.GapDriverRowsTotal,
			TraceMismatchRows: res.DiffSummary.TraceMismatchRows,
			Statement:         "旧看板 99.00% = 主链 90.00% + 补偿成功贡献 9.00pp；两期与合计均成立，差额 100% 来自补偿。",
		},
	}

	if *version != "" {
		rep, err := caliber.Fetch(reg, *version, rows, []string{caliber.PeriodW48, caliber.PeriodW49})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		printVersionReport(os.Stdout, rep)
	} else {
		printText(os.Stdout, env, res, v1Report, v2Report)
	}

	if *outPath != "" {
		b, err := json.MarshalIndent(env, "", "  ")
		if err != nil {
			fmt.Fprintln(os.Stderr, "JSON 编码失败：", err)
			os.Exit(1)
		}
		if err := os.WriteFile(*outPath, b, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "写报告失败：", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "JSON 报告已写入 %s（%d 字节）\n", *outPath, len(b))
	}
}

// shortPeriod 把期间 ID 转成报表里的短标签。
func shortPeriod(p string) string {
	switch p {
	case caliber.PeriodW48:
		return "W48 上期"
	case caliber.PeriodW49:
		return "W49 当期"
	case caliber.PeriodAll:
		return "两期合计"
	default:
		return p
	}
}

func pct(x float64) string { return caliber.FormatPct(x) }

func ppSigned(x float64) string {
	if x >= 0 {
		return "+" + caliber.FormatPP(x)
	}
	return caliber.FormatPP(x)
}

// printTable 按显示宽度对齐打印表格；widths 为每列目标显示宽度（0 表示不补齐）。
func printTable(w io.Writer, headers []string, rows [][]string, widths []int) {
	var b strings.Builder
	for i, h := range headers {
		width := 0
		if i < len(widths) {
			width = widths[i]
		}
		if width > 0 {
			b.WriteString(caliber.Pad(h, width))
		} else {
			b.WriteString(h)
		}
		b.WriteString("  ")
	}
	fmt.Fprintln(w, strings.TrimRight(b.String(), " "))
	for _, r := range rows {
		var line strings.Builder
		for i, cell := range r {
			width := 0
			if i < len(widths) {
				width = widths[i]
			}
			if width > 0 {
				line.WriteString(caliber.Pad(cell, width))
			} else {
				line.WriteString(cell)
			}
			line.WriteString("  ")
		}
		fmt.Fprintln(w, strings.TrimRight(line.String(), " "))
	}
}

func printVersionReport(w io.Writer, rep *caliber.Report) {
	fmt.Fprintf(w, "=== 按口径版本取数：%s（%s）===\n", rep.CaliberVersion, rep.CaliberName)
	fmt.Fprintln(w, "报表日期:", rep.ReportDate)
	rows := make([][]string, 0, len(rep.Rows))
	for _, r := range rep.Rows {
		rows = append(rows, []string{
			shortPeriod(r.Period), r.ChainScope,
			fmt.Sprintf("%d", r.Denominator), fmt.Sprintf("%d", r.Numerator), pct(r.Rate),
		})
	}
	printTable(w,
		[]string{"期间", "作用域", "分母", "分子", "成功率"},
		rows,
		[]int{12, 16, 10, 10, 12})
}

func printText(w io.Writer, env statsEnvelope, res *caliber.ReconcileResult, v1, v2 *caliber.Report) {
	fmt.Fprintln(w, "=== 任务队列成功率 · 口径拆分与版本核对（主链 vs 补偿 · 两期）===")
	fmt.Fprintf(w, "样本: 两期确定性台账 %d 条执行明细 = 主链 2200 + 补偿 %d；W48 主任务 1000 / W49 主任务 1200；出表日 %s\n\n",
		env.Anchor.LedgerRows, env.Anchor.CompRows, env.ReportDate)

	// [头条] 两口径并排。
	fmt.Fprintln(w, "[头条] 两种口径并排（同一套明细，报表按版本取数）")
	headRows := make([][]string, 0, 3)
	for _, b := range res.Bridges {
		headRows = append(headRows, []string{
			shortPeriod(b.Period),
			fmt.Sprintf("%s (%d/%d)", pct(b.V1Rate), b.V1Numerator, b.V1Denominator),
			fmt.Sprintf("%s (%d/%d)", pct(b.MainRate), b.MainNumerator, b.MainDenominator),
			ppSigned(b.Gap),
			fmt.Sprintf("%s (%d/%d)", pct(b.CompRate), b.CompNumerator, b.CompDenominator),
			pct(b.RescueRate),
		})
	}
	printTable(w,
		[]string{"期间", "旧v1混合率(分子/分母)", "v2主链率(分子/分母)", "主链-旧差", "v2补偿率(成功/数)", "主失败救援率"},
		headRows,
		[]int{12, 22, 22, 10, 20, 14})
	fmt.Fprintln(w, "对照: 看板旧口径报 99.00%，主链真值只有 90.00%，主链口径恰好低 9.00pp；W48/W49/合计三个视图完全一致。")
	fmt.Fprintln(w, "      旧口径把补偿成功加进成功分子（且明细无 chain_kind 可拆），这是 9pp 差距的唯一来源。")
	fmt.Fprintln(w)

	// [差额归因桥]。
	fmt.Fprintln(w, "[差额归因桥] 恒等式 v1_rate = main_rate + 补偿成功/主链分母")
	bridgeRows := make([][]string, 0, 3)
	for _, b := range res.Bridges {
		bridgeRows = append(bridgeRows, []string{
			shortPeriod(b.Period),
			pct(b.V1Rate), pct(b.MainRate), ppSigned(b.DeltaMain),
			ppSigned(b.DeltaComp), ppSigned(b.Gap), pct(b.CompGapShare),
		})
	}
	printTable(w,
		[]string{"期间", "v1旧率", "v2主链率", "Δ主链贡献", "Δ补偿贡献", "总差额", "差额中补偿占比"},
		bridgeRows,
		[]int{12, 10, 11, 12, 12, 10, 16})
	fmt.Fprintln(w, "读法: Δ主链=0.00pp；Δ补偿=+9.00pp（W48 90/1000、W49 108/1200、合计 198/2200）；")
	fmt.Fprintln(w, "      补偿占比 = Δ补偿/总差额 = 100.00%。九个点的差额全部落在补偿里，主链与补偿必须分开统计。")
	fmt.Fprintln(w)

	// [两期差异条数核对]。
	fmt.Fprintln(w, "[两期报表拆分 · 差异条数核对]")
	cntRows := make([][]string, 0, 3)
	for i, b := range res.Bridges[:2] {
		pd := res.PeriodDiffs[i]
		cntRows = append(cntRows, []string{
			shortPeriod(b.Period),
			fmt.Sprintf("%d", b.MainDenominator),
			fmt.Sprintf("%d", b.MainNumerator),
			fmt.Sprintf("%d", b.MainDenominator-b.MainNumerator),
			fmt.Sprintf("%d", pd.CompRows),
			fmt.Sprintf("%d", pd.GapDriverRows),
			fmt.Sprintf("%d", pd.CompFailedRows),
		})
	}
	cntRows = append(cntRows, []string{
		"两期合计", "2200", "1980", "220",
		fmt.Sprintf("%d", res.DiffSummary.CompensationRowsTotal),
		fmt.Sprintf("%d", res.DiffSummary.GapDriverRowsTotal),
		fmt.Sprintf("%d", res.DiffSummary.CompFailedRowsTotal),
	})
	printTable(w,
		[]string{"期间", "主链任务N", "主链成功", "主链失败", "补偿条数", "补偿成功=差异记录", "补偿失败"},
		cntRows,
		[]int{12, 10, 10, 10, 10, 20, 10})
	fmt.Fprintf(w, "  · 拆分划出补偿线明细共 %d 条：W48 %d 条、W49 %d 条（差异明细 CSV 逐行可核）。\n",
		res.DiffSummary.CompensationRowsTotal, res.PeriodDiffs[0].CompRows, res.PeriodDiffs[1].CompRows)
	fmt.Fprintf(w, "  · 其中改变成功率分子、与 9pp 差额严格同构的差异记录（补偿成功）共 %d 条：W48 %d 条、W49 %d 条；\n",
		res.DiffSummary.GapDriverRowsTotal, res.PeriodDiffs[0].GapDriverRows, res.PeriodDiffs[1].GapDriverRows)
	fmt.Fprintln(w, "    每条在其期间贡献 1/N：90/1000=9.00pp、108/1200=9.00pp，合计 198/2200=9.00pp。")
	fmt.Fprintf(w, "  · 补偿失败 %d 条（W48 %d / W49 %d）：旧口径同样不计成功，但拆分后在补偿线独立可见。\n",
		res.DiffSummary.CompFailedRowsTotal, res.PeriodDiffs[0].CompFailedRows, res.PeriodDiffs[1].CompFailedRows)
	fmt.Fprintf(w, "  · 回溯核对：归档两期 v1 旧报表（W48 990/1000=99.00%%、W49 1188/1200=99.00%%）")
	if res.DiffSummary.TraceMismatchRows == 0 {
		fmt.Fprintln(w, " 与新字段集上的 v1 等价投影逐格一致，回溯差异条数 = 0。")
	} else {
		fmt.Fprintf(w, " 发现 %d 处不一致：%+v\n", res.DiffSummary.TraceMismatchRows, res.TraceMismatches)
	}
	fmt.Fprintln(w, "    => 拆分不破坏旧口径：v2 报表可按 caliber_version=success-rate-v1.0 回溯出历史报表，新旧两期可对比。")
	fmt.Fprintln(w)

	// [字段集合]。
	fmt.Fprintln(w, "[指标口径字段集合] v2 口径必含字段（10 个，缺一不可）+ 随行技术字段")
	for _, f := range env.FieldSet {
		req := "必含"
		if !f.RequiredInV2 {
			req = "随行"
		}
		fmt.Fprintf(w, "  - %-16s %-16s [%s|%s] %s\n", string(f.ID), f.Column, f.Layer, req, f.Meaning)
		fmt.Fprintf(w, "      取值: %s\n", f.ValueDomain)
		fmt.Fprintf(w, "      缺失后果: %s\n", f.MissingEffect)
	}
	fmt.Fprintln(w, "  口径判定契约: outcome 仅取 success/failed（入仓校验拒绝其他值）；chain_kind 仅取 main/compensation；")
	fmt.Fprintln(w, "                补偿行 parent_task_id 必须指向存在的主链 task_id（断链即校验失败）。")
	fmt.Fprintln(w)

	// [版本与按版本取数]。
	fmt.Fprintln(w, "[口径版本与报表取数] 版本注册表（变更只发新版本，报表行携带版本号）")
	verRows := make([][]string, 0, len(env.CaliberVersions))
	for _, c := range env.CaliberVersions {
		split := "否(混合)"
		if c.SplitChains {
			split = "是(分线)"
		}
		verRows = append(verRows, []string{c.Version, c.Status, split, c.Formula})
	}
	printTable(w, []string{"版本号", "状态", "拆链", "公式"}, verRows, []int{26, 16, 10, 0})
	fmt.Fprintln(w, "  取数演示 Fetch(registry, version)：")
	printVersionReport(w, v1)
	fmt.Fprintln(w)
	printVersionReport(w, v2)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "  护栏: 请求未注册版本（如 success-rate-v0.9）返回 ErrUnknownVersion，不静默回退；重复注册已发布版本被拒绝。")
	fmt.Fprintln(w)

	// [字段必要性审计]。
	fmt.Fprintln(w, "[字段缺失必要性审计]（在本次两期数据上的定量后果）")
	auditRows := make([][]string, 0, len(env.FieldAudit))
	for _, a := range env.FieldAudit {
		auditRows = append(auditRows, []string{string(a.FieldID), a.Quantified})
	}
	printTable(w, []string{"缺失字段", "本次两期数据上的后果"}, auditRows, []int{16, 0})
	fmt.Fprintln(w)

	// [维度分布]。
	fmt.Fprintln(w, "[差额记录维度分布] 198 条补偿成功（gap driver）的散布")
	cov := res.Coverage
	fmt.Fprintf(w, "  租户: %s\n", formatCoverage(cov.Tenants))
	fmt.Fprintf(w, "  作业: %s\n", formatCoverage(cov.Jobs))
	fmt.Fprintf(w, "  批次: %s\n", formatCoverage(cov.Batches))
	fmt.Fprintf(w, "  补偿相位: %s\n", formatCoverage(cov.Phases))
	fmt.Fprintln(w, "  读法: 差额记录散布全部租户/5 个作业/10 个批次/4 类补偿相位，不是单一维度脏数据，而是口径结构性混合。")
	fmt.Fprintln(w)

	// [DDL]。
	fmt.Fprintln(w, "[落地 DDL / 取数约定]")
	for _, ddl := range env.DDL {
		fmt.Fprintln(w, "  "+ddl)
	}
	fmt.Fprintf(w, "\n结论: %s\n", env.Conclusion)
}

func formatCoverage(m map[string]int) string {
	keys := caliber.SortedMapKeys(m)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s:%d", k, m[k]))
	}
	return "map[" + strings.Join(parts, " ") + "]"
}
