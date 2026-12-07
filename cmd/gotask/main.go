package main

import (
	"fmt"
	"os"

	"gotask/api"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: gotask [demo|replay]")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "demo":
		runDemo()
	case "replay":
		runReplay()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", os.Args[1])
		os.Exit(2)
	}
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

func runReplay() {
	noop := func() error { return nil }
	steps := []api.Step{
		{Name: "backfill.chunk", Class: api.ClassScan, Reentrant: api.Reentrant, Fn: noop},
		{Name: "event.dedup", Class: api.ClassScan, Reentrant: api.Reentrant, Fn: noop},
		{Name: "quota.borrow", Class: api.ClassFund, Reentrant: api.Reentrant, Fn: noop},
		{Name: "quota.reclaim", Class: api.ClassFund, Reentrant: api.Reentrant, Fn: noop},
		{Name: "dag.compensate", Class: api.ClassFund, Reentrant: api.NonReentrant, Fn: noop},
		{Name: "schedule.catchup", Class: api.ClassPure, Reentrant: api.Reentrant, Fn: noop},
	}

	fmt.Println("== 必须幂等的步骤集合（带键可重入） ==")
	for _, e := range api.MustIdempotent() {
		fmt.Printf("  - %s [%s] %s\n", e.Step, e.Class, e.Reason)
	}

	p := api.NewPlanner()
	res, err := p.Simulate(api.SimConfig{
		Tasks: 9, FailTask: 3, Retries: 3, WriteSteps: steps, FailAfter: 4,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "simulate:", err)
		os.Exit(1)
	}

	fmt.Println("\n== 场景：9 任务、1 任务失败后重试 3 次、失败时已触达 5 步 ==")
	fmt.Println("无标记（一视同仁盲放）:", res.Baseline.BlindString())
	fmt.Println("有标记（按标记分流）  :", res.Marked.MarkedString(),
		fmt.Sprintf("跳过=%d 死信=%d", res.Skipped, res.DeadLetter))
	fmt.Printf("标记前后重复写入条数差值: %d 条\n", res.Baseline.BlindDupes-res.Marked.BlindDupes)
}
