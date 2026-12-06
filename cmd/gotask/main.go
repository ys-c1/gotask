package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"gotask/api"
	"gotask/internal/chain"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "demo":
		runDemo()
	case "chainsim":
		runChainSim(os.Args[2:])
	case "segdemo":
		runSegDemo()
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "未知子命令 %q\n\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: gotask <demo|chainsim|segdemo>")
	fmt.Fprintln(os.Stderr, "  demo      原有 DAG/补跑/退避/闸门演示")
	fmt.Fprintln(os.Stderr, "  chainsim  整链超时 vs 分层超时对比 + 链深上限核算（Markdown 报告）")
	fmt.Fprintln(os.Stderr, "  segdemo   20 层深链分 4 段提交，第 3 段失败后从检查点续跑演示")
}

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

func runChainSim(args []string) {
	fs := flag.NewFlagSet("chainsim", flag.ExitOnError)
	out := fs.String("out", "", "把 Markdown 报告写入该文件（默认打印到 stdout）")
	trials := fs.Int("trials", 0, "主表蒙特卡洛次数（默认 4000）")
	seed := fs.Int64("seed", 0, "随机种子（默认 20261207）")
	_ = fs.Parse(args)

	p := chain.DefaultParams()
	if *trials > 0 {
		p.Trials = *trials
		p.CapTrials = *trials / 2
		if p.CapTrials < 200 {
			p.CapTrials = 200
		}
	}
	if *seed != 0 {
		p.Seed = *seed
	}
	report := chain.RenderMarkdown(chain.RunStudy(p))
	if *out == "" {
		fmt.Print(report)
		return
	}
	if dir := filepath.Dir(*out); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintln(os.Stderr, "创建报告目录失败:", err)
			os.Exit(1)
		}
	}
	if err := os.WriteFile(*out, []byte(report), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "写报告失败:", err)
		os.Exit(1)
	}
	fmt.Printf("报告已写入 %s（%d 字节）\n", *out, len(report))
}

// runSegDemo 用真实 dag.Graph + chain.Orchestrator + 内存检查点演示：
// 20 层链切 4 段；第 3 段的 L14 首次提交必失败；检查点停在第 2 段；
// 故障排除后用同一 Store 新建编排器续跑，从第 3 段重新提交到完成。
func runSegDemo() {
	const n = 20
	g := api.NewGraph()
	calls := make(map[string]int)
	failL14 := true
	for i := 1; i <= n; i++ {
		name := chain.ChainName(i)
		deps := []string(nil)
		if i > 1 {
			deps = []string{chain.ChainName(i - 1)}
		}
		_ = g.Add(api.Step{
			Name: name,
			Deps: deps,
			Fn: func() error {
				calls[name]++
				if name == "L14" && failL14 {
					return fmt.Errorf("%w: L14 执行超过段内超时（演示故障）", api.ErrLayerTimeout)
				}
				return nil
			},
		})
	}
	order, err := g.Topo()
	if err != nil {
		fmt.Fprintln(os.Stderr, "topo:", err)
		os.Exit(1)
	}
	segs, _ := api.PlanChainSegments(order, 5)
	fmt.Println("分段计划（段号: 步骤）:")
	for _, seg := range segs {
		fmt.Printf("  段 %d: %v\n", seg.No, seg.Names)
	}

	store := api.NewChainMemoryStore()
	cfg := api.ChainOrchestratorConfig{
		ChainID:     "chain-20-demo",
		SegmentSize: 5,
		MaxAttempts: 1,
		MaxDepth:    api.RecommendedChainDepthCap, // 20 层硬上限校验
	}

	// 第一次提交：第 3 段失败（L14）。
	o1, err := api.NewChainOrchestrator(cfg, order, store, api.NewDAGSegmentExec(g, 0))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_, err = o1.Resume(context.Background())
	var sf *chain.SegmentFailure
	if !errors.As(err, &sf) {
		fmt.Fprintln(os.Stderr, "预期第 3 段失败，实为:", err)
		os.Exit(1)
	}
	cp1, _, _ := store.Load(cfg.ChainID)
	fmt.Printf("\n[第一次提交] %v\n", sf.Error())
	fmt.Printf("[检查点] CommittedSegment=%d, Done=%d 步 (%v...)\n", cp1.CommittedSegment, len(cp1.Done), cp1.Done[:3])
	fmt.Printf("[调用计数] L01–L10 各 %d 次；L11–L14 各 %d 次；L15–L20 各 %d 次\n",
		calls["L01"], calls["L11"], calls["L15"])

	// 故障排除（L14 恢复），模拟新进程用同一检查点存储续跑。
	failL14 = false
	o2, err := api.NewChainOrchestrator(cfg, order, store, api.NewDAGSegmentExec(g, 0))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	prog, err := o2.Resume(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, "续跑失败:", err)
		os.Exit(1)
	}
	fmt.Printf("\n[续跑] 完成=%v，本次提交段序列:", prog.Completed)
	for _, a := range prog.Ran {
		fmt.Printf(" 段%d(尝试%d, %d步)", a.No, a.Attempt, len(a.Done))
	}
	fmt.Println()
	cp2, _, _ := store.Load(cfg.ChainID)
	fmt.Printf("[检查点] CommittedSegment=%d, Done=%d 步\n", cp2.CommittedSegment, len(cp2.Done))
	fmt.Printf("[最终调用计数] L01–L10 各 %d 次（已提交段不重跑）；L11–L14 各 %d 次（失败点及前缀随第 3 段重跑）；L15 为 %d 次（首次在失败点之后未启动，续跑首次执行）；L16–L20 各 %d 次\n",
		calls["L01"], calls["L11"], calls["L15"], calls["L16"])
	if len(cp2.Done) != n || cp2.CommittedSegment != len(segs) {
		fmt.Fprintln(os.Stderr, "续跑后检查点不正确")
		os.Exit(1)
	}
}
