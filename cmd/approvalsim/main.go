// Command approvalsim 跑职责分离的对照实验并输出报告：
// 自审通过占比（有校验/无校验）、审批时长增量、必须分离的角色对清单、
// 审计同事务与分离事务的崩溃缺口。
//
//	go run ./cmd/approvalsim                       # 打印 Markdown 报告
//	go run ./cmd/approvalsim -out artifacts/approval-sod.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"gotask/internal/approval"
	"gotask/internal/sod"
)

func main() {
	out := flag.String("out", "", "把完整结果写成 JSON 到该路径")
	flag.Parse()

	cases := approval.BuildCorpus(approval.DefaultCorpus())
	// 小团队正路：只给管理员冲突补依据，展示“兼任但留痕”的放行路径。
	adminCases := approval.WithBasisForAdmins(cases)
	strict := sod.DefaultConfig()
	small := sod.SmallTeamConfig()
	lc := approval.DefaultLatency()

	printHeader()
	printPairs(approval.PairConflicts(strict, cases))
	printSelf(approval.SelfReview(strict, cases), approval.SelfReview(small, adminCases))
	printLatency(approval.Latency(lc, strict, cases))
	printPolicy(strict, small, cases)
	gaps, err := auditGap(strict, cases)
	if err != nil {
		fmt.Fprintln(os.Stderr, "审计一致性实验失败:", err)
		os.Exit(1)
	}
	printAudit(gaps)

	if *out != "" {
		rep := buildJSON(approval.PairConflicts(strict, cases), approval.SelfReview(strict, cases),
			approval.SelfReview(small, adminCases), approval.Latency(lc, strict, cases), gaps)
		f, err := os.Create(*out)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer f.Close()
		enc := json.NewEncoder(f)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("JSON 已写入", *out)
	}
}

func printHeader() {
	fmt.Println("# 审批职责分离对照报告")
	fmt.Println()
	fmt.Println("语料：200 笔审批请求，16% 由申请人兼任审批人；少量兼任执行人/审计员/")
	fmt.Println("配置管理员；20% 为大额，25% 的冲突参与者是管理员。参数固定、可复现。")
	fmt.Println()
}

func printPairs(ps []approval.PairReport) {
	fmt.Println("## 必须分离的角色对")
	fmt.Println()
	fmt.Println("| 角色对 | 硬性 | 语料冲突数 | 说明 |")
	fmt.Println("|---|---:|---:|---|")
	for _, p := range ps {
		hard := "否"
		if p.Hard {
			hard = "是"
		}
		fmt.Printf("| `%s` | %s | %d | %s |\n", p.Pair, hard, p.Conflicts, p.Note)
	}
	fmt.Println()
}

func printSelf(noCheck, small approval.SelfReviewReport) {
	fmt.Println("## 自审通过占比（有校验 vs 无校验）")
	fmt.Println()
	fmt.Println("| 版本 | 请求数 | 自审候选 | 自审通过 | 自审占比 | 被拒 | 豁免 |")
	fmt.Println("|---|---:|---:|---:|---:|---:|---:|")
	fmt.Printf("| 无校验 | %d | %d | %d | %.1f%% | 0 | 0 |\n",
		noCheck.Requests, noCheck.SelfCandidates, noCheck.SelfApprovedNoCheck, noCheck.SelfRatioNoCheck)
	fmt.Printf("| 有校验（%s） | %d | %d | %d | %.1f%% | %d | %d |\n",
		noCheck.Config, noCheck.Requests, noCheck.SelfCandidates, noCheck.SelfApprovedCheck,
		noCheck.SelfRatioCheck, noCheck.Blocked, noCheck.Exempted)
	fmt.Printf("| 有校验（%s，小团队） | %d | %d | %d | %.1f%% | %d | %d |\n",
		small.Config, small.Requests, small.SelfCandidates, small.SelfApprovedCheck,
		small.SelfRatioCheck, small.Blocked, small.Exempted)
	fmt.Println()
	fmt.Println("无校验版的自审占比正好复现题述的 16%；严格版把它压到 0。小团队版在")
	fmt.Println("管理员填写依据后放行 4 单（占比降到 2%），且每一单都必须留审计；")
	fmt.Println("非管理员的自审仍全部拒绝。依据缺失时同样拒绝（见上一行严格版口径）。")
	fmt.Println()
}

func printLatency(r approval.LatencyReport) {
	fmt.Println("## 分离后的审批时长增量")
	fmt.Println()
	fmt.Println("标定：正常审批 30 分钟；被拦下的自审需换人重批 +30 分钟；执行人冲突 +20 分钟；")
	fmt.Println("大额变更两种实现都追加 10 分钟复核。")
	fmt.Println()
	fmt.Println("| 指标 | 无校验 | 有校验 | 差值 |")
	fmt.Println("|---|---:|---:|---:|")
	fmt.Printf("| 总审批时长 | %d min | %d min | +%d min（+%.1f%%） |\n",
		r.NoCheckTotalMin, r.CheckTotalMin, r.DeltaTotalMin, r.DeltaPercent)
	fmt.Printf("| 平均每单 | %.1f min | %.1f min | +%.1f min |\n",
		r.NoCheckMeanMin, r.CheckMeanMin, r.CheckMeanMin-r.NoCheckMeanMin)
	fmt.Printf("| p95 | %d min | %d min | +%d min |\n", r.P95NoCheckMin, r.P95CheckMin, r.P95CheckMin-r.P95NoCheckMin)
	fmt.Printf("| 最长单笔 | — | %d min | — |\n", r.WorstCaseMin)
	fmt.Printf("| 需要换人重批 | 0 | %d 单 | +%d |\n", r.AddedWaiters, r.AddedWaiters)
	fmt.Println()
	fmt.Printf("读法：分离的代价全部来自 %d 单被拦下的冲突请求（其中 %d 单是自审），\n",
		r.AddedWaiters, r.SelfWaiters)
	fmt.Println("每单多等一次换人重批；不冲突的 68% 请求时长完全不变。")
	fmt.Println()
}

func printPolicy(strict, small sod.Config, cases []approval.Case) {
	fmt.Println("## 规则可配置性")
	fmt.Println()
	fmt.Printf("- 严格版 `%s`：管理员兼任关闭，所有角色对必须分离；大额线 %d。\n",
		strict.Version, strict.LargeAmountThreshold)
	fmt.Printf("- 小团队版 `%s`：允许管理员兼任，但仅限各对额度内（申请/审批 %d、申请/执行 %d），\n",
		small.Version, pairLimit(small, sod.Applicant, sod.Approver), pairLimit(small, sod.Applicant, sod.Executor))
	fmt.Printf("  必须填写依据，且金额达到 %d 时一律不允许兼任。\n", small.LargeAmountThreshold)
	fmt.Println("- 两类规则都保留不可删除的核心对：申请/审批、审批/执行、配置管理员/审批。")
	fmt.Println()
	// 金额加严演示：同一管理员兼任，在三个金额档上的结论。
	fmt.Println("| 金额 | 严格版 | 小团队版（有依据） |")
	fmt.Println("|---|---|---|")
	for _, amt := range []int{5000, 15000, small.LargeAmountThreshold} {
		fmt.Printf("| %d | %s | %s |\n", amt, verdict(strict, amt), verdict(small, amt))
	}
	fmt.Println()
}

func pairLimit(c sod.Config, a, b sod.Role) int {
	for _, p := range c.Pairs {
		if (p.A == a && p.B == b) || (p.A == b && p.B == a) {
			return p.AdminExemptBelow
		}
	}
	return 0
}

func verdict(c sod.Config, amount int) string {
	d := sod.Duty{
		Amount: amount, Basis: "小团队代批，已报备",
		Actors: map[sod.Role]sod.Actor{
			sod.Applicant: {ID: "alice", IsAdmin: true},
			sod.Approver:  {ID: "alice", IsAdmin: true},
		},
	}
	dec := sod.Evaluate(c, d)
	if dec.Allowed && dec.Exempted {
		return "放行（留痕）"
	}
	return "拒绝"
}

func auditGap(cfg sod.Config, cases []approval.Case) ([]approval.AuditConsistencyReport, error) {
	rows := make([]approval.AuditConsistencyReport, 0, 4)
	for _, pct := range []int{0, 10, 18, 30} {
		rep, err := approval.AuditConsistency(cfg, pct, cases, 20261208)
		if err != nil {
			return nil, err
		}
		rows = append(rows, rep)
	}
	return rows, nil
}

func printAudit(rows []approval.AuditConsistencyReport) {
	fmt.Println("## 审计一致性（状态与审计同事务 vs 先改状态后补审计）")
	fmt.Println()
	fmt.Println("| 步骤间崩溃概率 | 已通过决定 | 同事务缺口 | 分离事务缺口 | 分离缺口占比 |")
	fmt.Println("|---:|---:|---:|---:|---:|")
	for _, r := range rows {
		fmt.Printf("| %d%% | %d | %d | %d | %.1f%% |\n",
			r.CrashPct, r.Decisions, r.UnifiedMissing, r.SplitMissing, r.SplitGapRatio)
	}
	fmt.Println()
	fmt.Println("同事务版（审批记录+决定+审计一条 WAL）在任何崩溃概率下缺口为 0；")
	fmt.Println("分离事务版在提交间崩溃时留下“状态已改、审计缺失”的记录，缺口占比≈崩溃概率。")
	fmt.Println("这正是把审批记录放进同一事务的理由。")
	fmt.Println()
}

func buildJSON(pairs []approval.PairReport, noCheck, small approval.SelfReviewReport,
	lat approval.LatencyReport, gaps []approval.AuditConsistencyReport) map[string]any {
	return map[string]any{
		"corpus": map[string]any{
			"requests":        noCheck.Requests,
			"self_review_pct": 16,
			"seed":            20261208,
		},
		"pairs":       pairs,
		"self_review": map[string]any{"no_check": noCheck, "check": small},
		"latency":     lat,
		"audit":       gaps,
	}
}
