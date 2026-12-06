// Command writebackstat 确定性回放「步骤重跑 → 结果表重复 → 下游汇总翻倍」事故，
// 并排核对自增键版与业务键版、逐字段缺失消融、重跑/迁移两通道覆盖，
// 并导出机器可读的 JSON 报告。
//
//	go run ./cmd/writebackstat
//	go run ./cmd/writebackstat -out artifacts/writeback_stats.json | tee artifacts/writeback_report.txt
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"gotask/internal/writeback"
)

type report struct {
	Tool          string                      `json:"tool"`
	Anchor        anchor                      `json:"anchor"`
	Dimensions    dimensions                  `json:"dimensions"`
	Headline      writeback.Headline          `json:"headline_autoinc_vs_bizkey"`
	Ablation      []writeback.AblationRow     `json:"field_missing_ablation"`
	Coverage      []writeback.PairCoverage    `json:"rerun_migration_coverage"`
	Sweep         []writeback.SweepRow        `json:"rerun_fraction_sweep"`
	RerunCoverage writeback.DimensionCoverage `json:"rerun_dimension_coverage"`
	KeyFields     []writeback.FieldMeta       `json:"required_key_fields"`
	NotInKey      []writeback.FieldMeta       `json:"technical_fields_not_in_key"`
	DDL           []string                    `json:"recommended_ddl"`
	Conclusion    string                      `json:"conclusion"`
}

type anchor struct {
	LogicalRecords int     `json:"logical_records_N"`
	RerunRecords   int     `json:"rerun_records_R"`
	DupRate        float64 `json:"dup_rate_R_over_N"`
	Statement      string  `json:"statement"`
}

type dimensions struct {
	Tenants  []string `json:"tenants"`
	Jobs     []string `json:"jobs"`
	Batches  []string `json:"batches"`
	Steps    []string `json:"steps"`
	Entities []string `json:"entities"`
	Grid     string   `json:"grid"`
}

func main() {
	out := flag.String("out", "", "把 JSON 统计报告写到该路径（默认只打印文本表）")
	flag.Parse()

	ids := writeback.Identities()
	rerun := writeback.RerunSet(writeback.CanonicalN, writeback.CanonicalReruns)

	h := writeback.HeadlineBuild(ids, rerun)
	ab := writeback.Ablation(ids, rerun)
	cov := writeback.EvaluateCoverage(ids, rerun)
	sweep := writeback.Sweep(ids, []int{25, 50, writeback.CanonicalReruns, 150, 250})
	dimCov := writeback.RerunCoverage(ids, rerun)

	rep := report{
		Tool: "gotask cmd/writebackstat",
		Anchor: anchor{
			LogicalRecords: writeback.CanonicalN,
			RerunRecords:   writeback.CanonicalReruns,
			DupRate:        writeback.CanonicalDupRate,
			Statement:      "重复记录占比一成八 = 90 条重跑重复 / 500 条业务记录基数；自增表落表 590 行中重复行占 15.25%。",
		},
		Dimensions: dimensions{
			Tenants: writeback.DimTenants, Jobs: writeback.DimJobs, Batches: writeback.DimBatches,
			Steps: writeback.DimSteps, Entities: writeback.DimEntities,
			Grid: "2 租户 × 5 作业 × 5 业务批次 × 2 步骤 × 5 结果实体 = 500",
		},
		Headline:      h,
		Ablation:      ab,
		Coverage:      cov,
		Sweep:         sweep,
		RerunCoverage: dimCov,
		KeyFields:     writeback.FieldCatalog[:5],
		NotInKey:      writeback.TechnicalFields,
		DDL: []string{
			"ALTER TABLE step_result ADD COLUMN tenant_id VARCHAR(64) NOT NULL DEFAULT '';",
			"ALTER TABLE step_result ADD COLUMN job_id VARCHAR(128) NOT NULL DEFAULT '';",
			"ALTER TABLE step_result ADD COLUMN batch_no VARCHAR(64) NOT NULL DEFAULT '';",
			"ALTER TABLE step_result ADD COLUMN step_name VARCHAR(128) NOT NULL DEFAULT '';",
			"ALTER TABLE step_result ADD COLUMN entity_key VARCHAR(128) NOT NULL DEFAULT '';",
			"ALTER TABLE step_result ADD UNIQUE KEY uk_biz_writeback (tenant_id, job_id, batch_no, step_name, entity_key);",
			"-- 写回：INSERT ... ON DUPLICATE KEY UPDATE metric=VALUES(metric), run_id=VALUES(run_id), write_batch=VALUES(write_batch), written_at=VALUES(written_at);",
			"-- 重跑按批次覆盖：事务内按 (tenant_id,job_id,batch_no,step_name) 范围替换结果集（internal/writeback.Store.ReplaceScope）。",
		},
		Conclusion: fmt.Sprintf(
			"写回键必须包含 tenant_id+job_id+batch_no+step_name+entity_key 五字段；"+
				"自增主键版在标准回放中产生 %d 条重复记录，重复率 %.2f%%（90/500），下游 SUM 虚高 %.2f%%；"+
				"完整业务键 Upsert 后 %d 行、重复 0、SUM 与真值一致，且比自增版恰好少 %d 行（每条重跑差一条）。"+
				"逐字段剔除使审计重复率从 18%% 升至 68%%/98%% 并造成跨身份误覆盖；混入 run_id 只覆盖迁移不覆盖重跑，"+
				"混入 source_env 只覆盖重跑不覆盖迁移，证明键必须同时覆盖两条通道且不得含易变技术字段。",
			h.AutoDupRecords, h.DupRate*100, h.SumInflation*100, h.BizRows, h.RowDiff),
	}

	printText(rep)

	if *out != "" {
		b, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			fmt.Fprintln(os.Stderr, "JSON 编码失败：", err)
			os.Exit(1)
		}
		if err := os.WriteFile(*out, b, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "写报告失败：", err)
			os.Exit(1)
		}
		fmt.Printf("\nJSON 报告已写入 %s（%d 字节）\n", *out, len(b))
	}
}

func pct(x float64) string { return fmt.Sprintf("%.2f%%", x*100) }

func printText(r report) {
	h := r.Headline
	fmt.Println("=== 步骤结果写回 · 自增键 vs 业务键 确定性对照 ===")
	fmt.Printf("样本: %s；重跑 R=%d（确定性仿射抽样）\n\n", r.Dimensions.Grid, h.Reruns)

	fmt.Println("[头条] 两版写回同一条台账")
	fmt.Printf("%-22s %8s %8s %10s %12s %10s\n", "版本", "表行数", "重复记录", "重复率(对N)", "下游SUM", "汇总偏差")
	fmt.Printf("%-22s %8d %8d %10s %12d %9s\n", "自增主键INSERT(现状)", h.AutoRows, h.AutoDupRecords, pct(h.DupRate), h.AutoSum, pct(h.SumInflation))
	fmt.Printf("%-22s %8d %8d %10s %12d %9s\n", "业务键Upsert(修复)", h.BizRows, h.BizDupRecords, "0.00%", h.BizSum, "0.00%")
	fmt.Printf("对照: 自增版比业务键版多 %d 行 = 每条重跑必然多插一条；单步重跑最小例 真值1行/自增2行/业务键1行。\n\n", h.RowDiff)

	fmt.Println("[字段集合] 写回键必须包含（五字段，缺一不可）")
	for _, f := range r.KeyFields {
		fmt.Printf("  - %-16s %s\n", string(f.ID), f.Name)
		fmt.Printf("      守护: %s；缺失后果: %s\n", strings.Join(f.Guards, ","), f.MissingEffect)
	}
	fmt.Println("  禁入键的技术字段（随行记录）:")
	for _, f := range r.NotInKey {
		fmt.Printf("  - %-12s %s —— %s\n", string(f.ID), f.Name, f.MissingEffect)
	}

	fmt.Println("\n[字段缺失消融] 在自增版 590 行快照上按候选键审计 + 按候选键 Upsert 回放")
	fmt.Printf("%-22s %8s %8s %12s %10s %10s %12s\n",
		"候选键", "键值数", "冗余行", "审计重复率", "收敛行数", "误覆盖", "丢失身份")
	for _, a := range r.Ablation {
		label := a.Audit.SpecName
		if a.Drop != "" {
			label = "缺 " + a.Drop
		}
		fmt.Printf("%-22s %8d %8d %12s %10d %10d %12d\n",
			label, a.Audit.DistinctKeys, a.Audit.RedundantRows, pct(a.Audit.AuditDupRateN),
			a.Replay.FinalRows, a.Replay.WrongOverwrites, a.Replay.LostTruths)
	}
	fmt.Println("  读法: 完整键审计重复率=18.00%（=真实重跑重复）且 Upsert 后 0 误覆盖/0 丢失；")
	fmt.Println("        缺任一必填字段，审计重复率跳升至 68%/98%（不同业务记录撞键），Upsert 把它们误并/误覆盖。")

	fmt.Println("\n[场景覆盖] 同一候选键在重跑对(90)与迁移对(源→新环境 500 / 迁移重试 500)上的识别率")
	fmt.Printf("%-28s %14s %14s %14s %-8s %-8s\n", "候选键", "重跑未收敛", "迁移跨环境未收敛", "迁移重试未收敛", "覆盖重跑", "覆盖迁移")
	for _, c := range r.Coverage {
		fmt.Printf("%-28s %8d/%-4d %10d/%-4d %10d/%-4d %-8v %-8v\n",
			c.SpecName,
			c.RerunTotal-c.RerunRecognized, c.RerunTotal,
			c.MigrationCrossTotal-c.MigrationCrossRecognized, c.MigrationCrossTotal,
			c.MigrationRetryTotal-c.MigrationRetryRecognized, c.MigrationRetryTotal,
			c.CoverRerun, c.CoverMigration)
	}
	fmt.Println("  读法: biz+run_id 只覆盖迁移（重跑换新实例号→90/90 重复）；")
	fmt.Println("        biz+source_env 只覆盖重跑（迁移跨环境→500/500 重复）；只有五字段全键两通道全绿。")

	fmt.Println("\n[重跑比例扫描] 重复率 = R/N，且行差恒等于 R")
	fmt.Printf("%-10s %6s %12s %12s %14s %12s\n", "R/N", "R", "自增表行", "重复记录", "自增-业务键行差", "汇总虚高")
	for _, s := range r.Sweep {
		fmt.Printf("%-10s %6d %12d %12d %14d %11s\n",
			pct(s.RerunFraction), s.Reruns, s.AutoTableRows, s.AutoDuplicates,
			s.RowCountDifference, pct(s.SumInflation))
	}

	fmt.Println("\n[重跑集合维度分布]（确定性仿射抽样 90 条，应散布全维度）")
	d := r.RerunCoverage
	fmt.Printf("  租户: %v\n  作业: %v\n  批次: %v\n  步骤: %v\n  实体: %v\n",
		d.Tenants, d.Jobs, d.Batches, d.Steps, d.Entities)

	fmt.Println("\n[落地 DDL / 写回约定]")
	for _, ddl := range r.DDL {
		fmt.Println("  " + ddl)
	}
	fmt.Printf("\n结论: %s\n", r.Conclusion)
}
