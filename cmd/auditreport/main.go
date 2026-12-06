// Command auditreport 并排核对审计写入点"先置 vs 后置"两版的日志缺口，
// 并现场演示主审计槽失败时的临时文件降级与回灌。
//
// 用法：
//
//	go run ./cmd/auditreport [-out artifacts]
//
// 产出：
//
//	<out>/audit-gap-report.json      机器可读的核对结果
//	<out>/audit-ordering-report.md   规则与并排核对报告
//	<out>/audit-recovered.jsonl      降级记录回灌主槽后的物理证据
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gotask/internal/audit"
)

// failSink 模拟主审计本地存储不可写（磁盘故障/权限错误）。
type failSink struct{ msg string }

func (f failSink) Append(*audit.Record) error { return errors.New(f.msg) }

type rulesDoc struct {
	OrderingConstraint string `json:"ordering_constraint"`
	IdentityRule       string `json:"identity_rule"`
	BlockingRule       string `json:"blocking_rule"`
	DegradationPath    string `json:"degradation_path"`
}

type degradationDemo struct {
	PrimaryFailure    string `json:"primary_failure"`
	SpoolDir          string `json:"spool_dir"`
	SpoolFile         string `json:"spool_file"`
	SpoolRecords      int    `json:"spool_records"`
	RecoveredFile     string `json:"recovered_file"`
	ReplayedRecords   int    `json:"replayed_records"`
	RecoveredLines    int    `json:"recovered_lines"`
	IdentityPreserved bool   `json:"identity_preserved"`
}

type fileReport struct {
	GeneratedAt string          `json:"generated_at"`
	Rules       rulesDoc        `json:"rules"`
	Gap         audit.GapReport `json:"gap"`
	Degradation degradationDemo `json:"degradation_demo"`
	Reproduce   []string        `json:"reproduce"`
}

func main() {
	outDir := flag.String("out", "artifacts", "报告输出目录")
	flag.Parse()

	rep := audit.RunQuotaGapCheck()

	demo, err := runDegradationDemo(*outDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "降级演示失败：%v\n", err)
		os.Exit(1)
	}

	fr := fileReport{
		GeneratedAt: time.Now().Format(time.RFC3339),
		Rules: rulesDoc{
			OrderingConstraint: "O-1: 任何副作用（状态变更/事务/外部调用）之前，必须先把含 operator 与 request_id 的审计记录持久化到主槽或降级临时槽并取得回执；写入点由 audit.Recorder.AuditBefore/Execute 强制，调用方无法把审计挪到事务之后。",
			IdentityRule:       "I-1: Record.Operator 与 Record.RequestID 必填，缺失即 ErrMissingOperator/ErrMissingRequestID，不产生记录且任何策略下都不执行副作用。",
			BlockingRule:       "P-1（与 O-1 正交的单独规则）: Policy.BlockOnFailure 默认 true（fail-closed）——主槽与临时降级槽均写不进时返回 ErrAuditBlocked，副作用不执行；显式置 false 仅用于可容忍丢失的低风险路径，且该请求计入缺口统计。",
			DegradationPath:    "主审计槽写入失败 -> audit.TempSpool 在临时目录落 gotask-audit-*.jsonl（记录带 degraded=true 与 fallback_path）-> 主槽恢复后 audit.DrainSpool 回灌并删除临时文件。",
		},
		Gap:         rep,
		Degradation: demo,
		Reproduce: []string{
			"go test ./internal/audit/ -run 'TestOrderReversalMissingCount|TestExecuteAuditBeforeSideEffect|TestTempFallbackAndReplay' -v",
			"make test",
			"go run ./cmd/auditreport -out artifacts",
		},
	}

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fatal(err)
	}
	jsonPath := filepath.Join(*outDir, "audit-gap-report.json")
	mdPath := filepath.Join(*outDir, "audit-ordering-report.md")
	if err := writeJSON(jsonPath, fr); err != nil {
		fatal(err)
	}
	if err := os.WriteFile(mdPath, []byte(renderMarkdown(fr)), 0o644); err != nil {
		fatal(err)
	}

	printStdout(fr, jsonPath, mdPath)

	// 结果闸门：核对数字必须与审计结论一致，否则命令非零退出。
	if rep.CorpusSize != 100 || rep.FailureCount != 30 ||
		rep.PreLogged != 100 || rep.PostLogged != 70 ||
		rep.MissingInPost != 30 || mathAbs(rep.GapRatio-0.30) > 1e-12 {
		fmt.Fprintf(os.Stderr, "核对失败：计数异常 %+v\n", rep)
		os.Exit(1)
	}
	if demo.ReplayedRecords != 1 || !demo.IdentityPreserved {
		fmt.Fprintf(os.Stderr, "降级回灌核对失败：%+v\n", demo)
		os.Exit(1)
	}
}

func runDegradationDemo(outDir string) (degradationDemo, error) {
	d := degradationDemo{PrimaryFailure: "failSink: 模拟主审计本地存储不可写"}
	spoolDir, err := os.MkdirTemp("", "gotask-audit-spool-*")
	if err != nil {
		return d, err
	}
	d.SpoolDir = spoolDir
	spool, err := audit.NewTempSpool(spoolDir)
	if err != nil {
		return d, err
	}
	d.SpoolFile = spool.Path()

	rec := audit.New(failSink{msg: "主审计文件所在卷不可写"}, audit.WithFallback(spool))
	req := audit.Request{
		RequestID: "REQ-DEGRADE-0001",
		Operator:  "alice",
		Action:    "quota.borrow",
		Resource:  "batch->online",
	}
	before, err := rec.AuditBefore(req)
	if err != nil {
		return d, fmt.Errorf("前置审计应经降级成功: %w", err)
	}
	if !before.Degraded {
		return d, errors.New("降级记录未标记 Degraded")
	}
	spoolData, err := os.ReadFile(spool.Path())
	if err != nil {
		return d, err
	}
	d.SpoolRecords = strings.Count(strings.TrimSpace(string(spoolData)), "\n") + 1
	if err := spool.Close(); err != nil {
		return d, err
	}

	recoveredPath := filepath.Join(outDir, "audit-recovered.jsonl")
	_ = os.Remove(recoveredPath) // 生成物每次重新开始，保持报告可复现
	primary, err := audit.NewFileSink(recoveredPath)
	if err != nil {
		return d, err
	}
	n, err := audit.DrainSpool(spoolDir, primary)
	if err != nil {
		_ = primary.Close()
		return d, err
	}
	if err := primary.Close(); err != nil {
		return d, err
	}
	d.ReplayedRecords = n
	d.RecoveredFile = recoveredPath

	recData, err := os.ReadFile(recoveredPath)
	if err != nil {
		return d, err
	}
	text := string(recData)
	d.RecoveredLines = strings.Count(strings.TrimSpace(text), "\n") + 1
	d.IdentityPreserved = strings.Contains(text, `"request_id":"REQ-DEGRADE-0001"`) &&
		strings.Contains(text, `"operator":"alice"`) &&
		strings.Contains(text, `"degraded":true`)

	_ = os.RemoveAll(spoolDir)
	return d, nil
}

func writeJSON(path string, v fileReport) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return os.WriteFile(path, b, 0o644)
}

func renderMarkdown(fr fileReport) string {
	g := fr.Gap
	var b strings.Builder
	b.WriteString("# 审计写入点顺序核对报告\n\n")
	b.WriteString(fmt.Sprintf("生成时间：%s\n\n", fr.GeneratedAt))
	b.WriteString("## 1. 顺序约束（O-1）\n\n")
	b.WriteString(fr.Rules.OrderingConstraint + "\n\n")
	b.WriteString("代码强制点：`internal/audit/audit.go` 的 `Recorder.AuditBefore` 与 `Recorder.Execute`；")
	b.WriteString("顺序由测试 `TestExecuteAuditBeforeSideEffect` 以事件轨迹断言为 `audit-before → side-effect`。\n\n")
	b.WriteString("## 2. 身份规则（I-1）\n\n")
	b.WriteString(fr.Rules.IdentityRule + "\n\n")
	b.WriteString("## 3. 审计失败阻断规则（P-1，单独定规则）\n\n")
	b.WriteString(fr.Rules.BlockingRule + "\n\n")
	b.WriteString("## 4. 降级路径\n\n")
	b.WriteString(fr.Rules.DegradationPath + "\n\n")
	b.WriteString("## 5. 前置 / 后置两版并排核对\n\n")
	b.WriteString(fmt.Sprintf("语料：%d 条 `quota.borrow` 请求（真实调用 `internal/quota.TryBorrow`）；", g.CorpusSize))
	b.WriteString(fmt.Sprintf("下标 `i%%10 ∈ {0,1,2}` 的 %d 条指向不存在的配额组 `ghost`，操作返回 `model.ErrBadOption`，为确定性失败分布。\n\n", g.FailureCount))
	b.WriteString("| 版本 | 审计写入点 | 请求总数 | 副作用失败 | 已写审计 | 缺失日志 | 缺口率 |\n")
	b.WriteString("|---|---|---:|---:|---:|---:|---:|\n")
	b.WriteString(fmt.Sprintf("| **前置版（O-1 合规）** | 副作用/事务之前，独立追加流 | %d | %d | **%d** | **%d** | **%.1f%%** |\n",
		g.CorpusSize, g.FailureCount, g.PreLogged, 0, 0.0))
	b.WriteString(fmt.Sprintf("| **后置版（顺序颠倒/现状）** | 执行之后、事务之后，仅成功路径 | %d | %d | **%d** | **%d** | **%.1f%%** |\n\n",
		g.CorpusSize, g.FailureCount, g.PostLogged, g.MissingInPost, g.GapRatio*100))
	b.WriteString(fmt.Sprintf("**核对结论：顺序颠倒时缺失日志 %d 条（%d/%d = %.1f%%），与审计指出的“缺口占比三成”一致；前置版缺失 0 条。**\n\n",
		g.MissingInPost, g.MissingInPost, g.CorpusSize, g.GapRatio*100))

	b.WriteString("### 后置版缺失的请求号\n\n")
	for i, id := range g.MissingRequestIDs {
		if i%10 == 0 {
			b.WriteString("\n")
		}
		b.WriteString("`" + id + "` ")
	}
	b.WriteString("\n\n")

	b.WriteString("### 顺序轨迹（前置版，每条请求 audit 先于 op）\n\n")
	b.WriteString("```\n")
	for _, e := range g.PreOrderTrace {
		b.WriteString(e + "\n")
	}
	b.WriteString("```\n\n")

	d := fr.Degradation
	b.WriteString("## 6. 降级路径现场演示\n\n")
	b.WriteString(fmt.Sprintf("- 主槽故障注入：`%s`\n", d.PrimaryFailure))
	b.WriteString(fmt.Sprintf("- 降级临时文件：`%s`（写入 %d 条，带 operator/request_id/degraded）\n", d.SpoolFile, d.SpoolRecords))
	b.WriteString(fmt.Sprintf("- 回灌目标：`%s`（回灌 %d 条，文件 %d 行，身份完整=%v）\n",
		d.RecoveredFile, d.ReplayedRecords, d.RecoveredLines, d.IdentityPreserved))
	b.WriteString("- 闭环由 `TestTempFallbackAndReplay` 与 `TestDrainSpoolKeepsFileWhenSinkFails` 覆盖。\n\n")

	b.WriteString("## 7. 复现\n\n")
	for _, c := range fr.Reproduce {
		b.WriteString("```bash\n" + c + "\n```\n")
	}
	return b.String()
}

func printStdout(fr fileReport, jsonPath, mdPath string) {
	g := fr.Gap
	fmt.Println("审计写入点顺序并排核对（100 条 quota.borrow，确定性 30 条失败）")
	fmt.Println("----------------------------------------------------------------")
	fmt.Printf("%-22s %-28s %6s %6s %6s %6s\n", "版本", "写入点", "总数", "失败", "已写", "缺失")
	fmt.Printf("%-22s %-28s %6d %6d %6d %6d  缺口 %.1f%%\n",
		"前置 O-1", "副作用/事务之前", g.CorpusSize, g.FailureCount, g.PreLogged, 0, 0.0)
	fmt.Printf("%-22s %-28s %6d %6d %6d %6d  缺口 %.1f%%\n",
		"后置(现状)", "执行后/仅成功路径", g.CorpusSize, g.FailureCount, g.PostLogged, g.MissingInPost, g.GapRatio*100)
	fmt.Println("----------------------------------------------------------------")
	fmt.Printf("顺序颠倒缺失日志：%d 条（%.0f%%）；前置版缺失：0 条\n", g.MissingInPost, g.GapRatio*100)
	d := fr.Degradation
	fmt.Printf("降级演示：主槽失败 -> 临时文件 %s -> 回灌 %s（%d 条，身份完整=%v）\n",
		d.SpoolFile, d.RecoveredFile, d.ReplayedRecords, d.IdentityPreserved)
	fmt.Printf("报告已写入：%s\n          %s\n", jsonPath, mdPath)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "auditreport:", err)
	os.Exit(1)
}

// mathAbs 避免在 main 里引入 math 仅为一个比较。
func mathAbs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}
