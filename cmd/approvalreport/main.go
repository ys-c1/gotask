// Command approvalreport 并排核对“撤回保留历史”与“撤回清空历史”两版实现，
// 产出撤回必留记录集合、存储增量与可追溯性差值报告。
//
// 用法：
//
//	go run ./cmd/approvalreport [-out artifacts]
//
// 产出：
//
//	<out>/approval-withdraw-gap.json  机器可读的核对结果
//	<out>/approval-withdraw-gap.md    报告
//	<out>/approval-chain-export.json  一条完整撤回链的导出快照（含两轮）
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gotask/internal/approval"
)

type rulesDoc struct {
	RetainedKinds []string                 `json:"retained_kinds"`
	Rules         []approval.RetentionRule `json:"rules"`
	RoundRules    []string                 `json:"round_rules"`
}

type fileReport struct {
	GeneratedAt string             `json:"generated_at"`
	Rules       rulesDoc           `json:"rules"`
	Gap         approval.GapReport `json:"gap"`
	Export      approval.Export    `json:"export"`
	Reproduce   []string           `json:"reproduce"`
}

func main() {
	outDir := flag.String("out", "artifacts", "报告输出目录")
	flag.Parse()

	rep, err := approval.RunWithdrawGapCheck()
	if err != nil {
		fatal(err)
	}
	ex, err := sampleExport()
	if err != nil {
		fatal(err)
	}

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fatal(err)
	}
	fr := fileReport{
		GeneratedAt: time.Now().Format(time.RFC3339),
		Rules: rulesDoc{
			RetainedKinds: approval.RetainedKinds(),
			Rules:         approval.RetentionRules(),
			RoundRules: []string{
				"撤回不回到初始状态：旧轮次的提交/审批/结论/撤回/通知/事务失效记录全部保留，轮次冻结为 withdrawn 且只读。",
				"撤回必须通知每一位已作出决定的审批人，通知留痕（notify 记录 + Notification），否则默认拒绝撤回。",
				"重提必定分配新的轮次号（round = parent + 1），旧轮次作为 parent 关联；旧轮次只读，任何写入返回 ErrRoundReadOnly。",
				"旧轮次的事务在撤回时标记 withdrawn，MergeTransaction 拒绝再合并进新轮次（ErrTransactionWithdrawn）。",
			}},
		Gap:    rep,
		Export: ex,
		Reproduce: []string{
			"go test ./internal/approval/ -run 'TestWithdrawRetainsHistory|TestWithdrawNotifiesApprovers|TestResubmitNewRoundOldReadOnly|TestOldTransactionCannotMerge|TestExportByRound' -v",
			"make test",
			"go run ./cmd/approvalreport -out artifacts",
		},
	}

	jsonPath := filepath.Join(*outDir, "approval-withdraw-gap.json")
	mdPath := filepath.Join(*outDir, "approval-withdraw-gap.md")
	exportPath := filepath.Join(*outDir, "approval-chain-export.json")
	if err := writeJSON(jsonPath, fr); err != nil {
		fatal(err)
	}
	if err := os.WriteFile(mdPath, []byte(renderMarkdown(fr)), 0o644); err != nil {
		fatal(err)
	}
	exportBytes, err := json.MarshalIndent(ex, "", "  ")
	if err != nil {
		fatal(err)
	}
	if err := os.WriteFile(exportPath, append(exportBytes, '\n'), 0o644); err != nil {
		fatal(err)
	}

	printStdout(fr, jsonPath, mdPath, exportPath)

	// 结果闸门：数字必须与核对结论一致，否则命令非零退出。
	if rep.CorpusSize != approval.CorpusSize || rep.WithdrawnChains != approval.WithdrawnChains ||
		rep.CleanChains != approval.CleanChains || rep.MissingRecords != 216 ||
		rep.RetainedRecords != 800 || rep.ClearedRecords != 584 ||
		absFloat(rep.GapRatio-0.27) > 1e-12 || rep.StorageDeltaBytes <= 0 ||
		len(rep.TraceabilityLoss) == 0 {
		fmt.Fprintf(os.Stderr, "核对失败：计数异常 %+v\n", rep)
		os.Exit(1)
	}
}

func sampleExport() (approval.Export, error) {
	c, err := approval.NewChain("release-2026-12")
	if err != nil {
		return approval.Export{}, err
	}
	if _, err := c.Submit("applicant", "release-v1", []string{"alice", "bob"}, 100); err != nil {
		return approval.Export{}, err
	}
	if err := c.AttachTransaction("TX-1001", 1, 105); err != nil {
		return approval.Export{}, err
	}
	if err := c.Approve(1, "alice", 110); err != nil {
		return approval.Export{}, err
	}
	if err := c.Approve(1, "bob", 120); err != nil {
		return approval.Export{}, err
	}
	if err := c.Withdraw("applicant", "发布窗口调整", 200); err != nil {
		return approval.Export{}, err
	}
	if _, err := c.Resubmit("applicant", "release-v2", []string{"alice", "bob"}, 300); err != nil {
		return approval.Export{}, err
	}
	if err := c.AttachTransaction("TX-2001", 2, 305); err != nil {
		return approval.Export{}, err
	}
	if err := c.Approve(2, "alice", 310); err != nil {
		return approval.Export{}, err
	}
	return c.Export(), nil
}

func writeJSON(path string, v fileReport) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func renderMarkdown(fr fileReport) string {
	g := fr.Gap
	var b strings.Builder
	b.WriteString("# 撤回保留历史 · 并排核对报告\n\n")
	b.WriteString(fmt.Sprintf("生成时间：%s\n\n", fr.GeneratedAt))

	b.WriteString("## 1. 撤回时必须保留的记录集合\n\n")
	b.WriteString("撤回不是回到初始状态，而是终止一个具体版本。以下记录缺任一类都会留下审计断点：\n\n")
	b.WriteString("| 记录类型 | 必留 | 字段 | 承载的审计问题 |\n|---|---|---|---|\n")
	for _, r := range fr.Rules.Rules {
		b.WriteString(fmt.Sprintf("| `%s` | %v | %s | %s |\n",
			r.Kind, r.Required, strings.Join(r.Fields, ", "), r.Reason))
	}
	b.WriteString("\n### 轮次规则\n\n")
	for _, r := range fr.Rules.RoundRules {
		b.WriteString("- " + r + "\n")
	}

	b.WriteString("\n## 2. 两版并排核对\n\n")
	b.WriteString(fmt.Sprintf("- 语料：%d 条链，其中 %d 条撤回后重提、%d 条正常走完审批。\n",
		g.CorpusSize, g.WithdrawnChains, g.CleanChains))
	b.WriteString(fmt.Sprintf("- 保留历史版：%d 条记录，%d 字节。\n", g.RetainedRecords, g.RetainedBytes))
	b.WriteString(fmt.Sprintf("- 清空历史版：%d 条记录，%d 字节。\n", g.ClearedRecords, g.ClearedBytes))
	b.WriteString(fmt.Sprintf("- 审计缺口：%d 条，占保留版 %.2f%%（%d/%d）。\n",
		g.MissingRecords, g.GapRatio*100, g.MissingRecords, g.RetainedRecords))
	b.WriteString(fmt.Sprintf("- 存储增量：保留版比清空版多 %d 字节，换来 %d 条可追溯记录。\n",
		g.StorageDeltaBytes, g.MissingRecords))

	b.WriteString("\n### 2.1 按记录类型的覆盖\n\n")
	b.WriteString("| 记录类型 | 保留版（被撤回轮次） | 清空版（被撤回轮次） | 清空后仍可追溯 |\n|---|---|---|---|\n")
	for _, rc := range g.RuleCoverage {
		b.WriteString(fmt.Sprintf("| `%s` | %d | %d | %v |\n", rc.Kind, rc.Retained, rc.Cleared, rc.Traceable))
	}

	b.WriteString("\n### 2.2 可追溯性差值\n\n")
	if len(g.TraceabilityLoss) == 0 {
		b.WriteString("无丢失。\n")
	} else {
		b.WriteString("清空历史版无法回答以下问题：\n\n")
		for _, q := range g.TraceabilityLoss {
			b.WriteString("- " + q + "\n")
		}
	}

	b.WriteString("\n## 3. 导出快照\n\n")
	b.WriteString("一条含两轮的撤回链见 `approval-chain-export.json`：第 1 轮保留全部审批与撤回记录且只读，")
	b.WriteString("第 2 轮是重提后的新轮次，parent 指向第 1 轮。审计按 `rounds[].no` 与 `records[].round` 逐条核对。\n")
	return b.String()
}

func printStdout(fr fileReport, paths ...string) {
	g := fr.Gap
	fmt.Printf("语料 %d 条链（撤回 %d / 正常 %d）\n", g.CorpusSize, g.WithdrawnChains, g.CleanChains)
	fmt.Printf("保留版 %d 条记录 / 清空版 %d 条，缺口 %d（%.2f%%），存储增量 %d 字节\n",
		g.RetainedRecords, g.ClearedRecords, g.MissingRecords, g.GapRatio*100, g.StorageDeltaBytes)
	fmt.Printf("可追溯性丢失 %d 项\n", len(g.TraceabilityLoss))
	for i := range paths {
		fmt.Printf("  -> %s\n", paths[i])
	}
}

func absFloat(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "核对失败：%v\n", err)
	os.Exit(1)
}
