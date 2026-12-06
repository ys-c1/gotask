package main

import (
	"flag"
	"fmt"
	"os"

	"gotask/api"
	"gotask/internal/queue"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "demo":
		runDemo()
	case "compat-audit":
		os.Exit(runCompatAudit(os.Args[2:]))
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "未知子命令：%s\n\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: gotask <demo|compat-audit> [flags]")
	fmt.Fprintln(os.Stderr, "  demo            运行 DAG/退避/补跑/闸门演示")
	fmt.Fprintln(os.Stderr, "  compat-audit    两版队列消息查验并生成 artifacts/compat-audit/ 报告")
}

// runDemo 保持历史演示输出不变（验证脚本会核对该输出）。
func runDemo() {
	g := api.NewGraph()
	_ = g.Add(api.Step{Name: "fetch", Fn: func() error { fmt.Println("  fetch"); return nil }})
	_ = g.Add(api.Step{Name: "clean", Deps: []string{"fetch"}, Fn: func() error { fmt.Println("  clean"); return nil },
		Comp: func() error { fmt.Println("  undo clean"); return nil }})
	_ = g.Add(api.Step{Name: "write", Deps: []string{"clean"}, Fn: func() error { fmt.Println("  write"); return nil }})
	order, err := g.Topo()
	fmt.Println("topo:", order, "err:", err)
	run, err := g.Run(nil)
	fmt.Println("run done:", run.Done, "err:", err, "compensated:", g.Compensate(run.Done))

	o := api.DefaultOptions()
	fmt.Println("delays:", api.Delays(o))
	fmt.Println("catchup:", api.PlanCatchUp(api.Plan{Every: 60, Catch: true, MaxRun: 3}, 0, 600))

	m, _ := api.NewGate(api.Gate{Name: "release", Timeout: 30})
	fmt.Println("gate:", m.Tick(10), "->", m.Tick(50))
}

// runCompatAudit 执行两版消息查验，打印关键数字；硬不变量不满足时退出码 1。
func runCompatAudit(args []string) int {
	fs := flag.NewFlagSet("compat-audit", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	outDir := fs.String("out", "artifacts/compat-audit", "查验报告输出目录")
	n := fs.Int("n", queue.DefaultCorpusSize, "查验语料条数")
	seed := fs.Int64("seed", queue.DefaultSeed, "语料随机种子（旧版判定固定 i%7==2，100 条中 14 条）")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}

	rep, err := queue.RunAuditWith(queue.AuditOptions{Dir: *outDir, N: *n, Seed: *seed})
	if err != nil {
		fmt.Fprintln(os.Stderr, "compat-audit 失败：", err)
		return 1
	}

	fmt.Println("=== 队列消息结构版本兼容查验 ===")
	fmt.Printf("语料：%d 条（带版本 v2=%d，无版本 v1=%d，seed=%d）\n",
		rep.Total, rep.Versioned, rep.Legacy, rep.Seed)
	fmt.Printf("修复前严格入口反序列化失败：%d/%d = %.1f%%（失败均为无版本旧消息）\n",
		rep.NaiveFail, rep.Total, rep.NaiveRate*100)
	fmt.Printf("修复后兼容入口解码成功：%d/%d = %.1f%%\n",
		rep.Total-rep.CompatFail, rep.Total, rep.CompatRate*100)
	fmt.Printf("未知字段回写保留：%d/%d\n", rep.UnknownKept, rep.UnknownTotal)
	fmt.Printf("旧任务执行成功率：%d/%d = %.1f%%\n",
		rep.LegacyExecOK, rep.LegacyExecTotal, rep.LegacyExecRate*100)
	fmt.Printf("全部任务执行成功率：%d/%d = %.1f%%\n",
		rep.AllExecOK, rep.AllExecTotal, rep.AllExecRate*100)
	fmt.Printf("报告已写入：%s（REPORT.md / stats.json / corpus.jsonl / results.jsonl）\n", *outDir)

	if violations := rep.InvariantViolations(); len(violations) > 0 {
		for _, v := range violations {
			fmt.Fprintln(os.Stderr, " invariant 违规：", v)
		}
		return 1
	}
	fmt.Println("全部兼容不变量通过：版本双写校验、旧版可读、未知字段不丢、旧任务可执行。")
	return 0
}
