package main

import (
	"fmt"
	"os"

	"gotask/api"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: gotask demo | readiness")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "demo":
		demo()
	case "readiness":
		readinessDemo()
	default:
		fmt.Fprintln(os.Stderr, "unknown command:", os.Args[1])
		os.Exit(2)
	}
}

func demo() {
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

// readinessDemo 用同一份 100 轮场景摊开两版调度：时间版复现 23% 空读，
// 信号 + 就绪检查版零空读，打印空读与延迟的核对差值。
func readinessDemo() {
	cfg := api.BuildConfig{
		Rounds: 100, Every: 3600, LateFraction: 0.21, MissingFraction: 0.02,
		TimeoutTicks: 20, MaxLateTicks: 19, Seed: 42, Sources: []string{"orders"},
	}
	rounds, _ := api.BuildRounds(cfg)
	c := api.CompareVersions(rounds, cfg.Sources, cfg.Every, cfg.TimeoutTicks)
	fmt.Println(c)

	verdict, reasons := api.MustCheck(api.TaskSpec{
		Name:        "daily-sum",
		ReadsInput:  true,
		AllUpstream: []api.Source{{Name: "orders", Jitter: true, HasReadyAPI: true}},
	})
	fmt.Println("daily-sum 就绪检查:", verdict, reasons)
}
