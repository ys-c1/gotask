package main

import (
	"encoding/json"
	"fmt"
	"os"

	"gotask/api"
	"gotask/internal/overload"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "demo":
		runDemo()
	case "overload":
		runOverload()
	case "replay":
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: gotask replay <drop-records.jsonl>")
			os.Exit(2)
		}
		runReplay(os.Args[2])
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "未知子命令: %s\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: gotask <demo|overload|replay <jsonl>>")
	fmt.Fprintln(os.Stderr, "  demo      运行 DAG/退避/补跑/闸门 骨架演示")
	fmt.Fprintln(os.Stderr, "  overload  事件过载：只丢弃 vs 先反压对照、阈值区间核对、生成回放记录")
	fmt.Fprintln(os.Stderr, "  replay    读回 JSONL 丢弃记录并做事后回放判定")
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

func runOverload() {
	out := "artifacts/overload"
	if len(os.Args) >= 3 {
		out = os.Args[2]
	}
	a, err := overload.RunAnalysis(out)
	if err != nil {
		fmt.Fprintln(os.Stderr, "overload 分析失败:", err)
		os.Exit(1)
	}
	a.PrintSummary()
}

func runReplay(path string) {
	recs, err := overload.ReadJSONL(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	rep := overload.Replay(recs)
	b, _ := json.MarshalIndent(map[string]any{
		"file":      path,
		"total":     rep.Total,
		"correct":   rep.Correct,
		"mis_drop":  rep.MisDrop,
		"mis_share": rep.MisShare,
		"by_reason": rep.ByReason,
		"mis_ids":   rep.MisIDs,
	}, "", "  ")
	fmt.Println(string(b))
	if rep.MisDrop > 0 {
		fmt.Fprintf(os.Stderr, "注意：%d 条高价值事件被判为误丢，详见记录 verdict 字段或 artifacts/overload/replay-report.json。\n", rep.MisDrop)
	}
}
