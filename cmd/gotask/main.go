package main

import (
	"fmt"
	"os"

	"gotask/api"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: gotask demo")
		os.Exit(2)
	}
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

	// 分档审批：同一超时点，按金额与影响面落不同默认动作。
	reg := api.NewRegistry("pay")
	for _, c := range []api.Change{
		{Amount: 5_000, BlastRadius: 3},
		{Amount: 300_000, BlastRadius: 20},
		{Amount: 20_000_000, BlastRadius: 20_000},
		{Amount: 5_000, BlastRadius: 3, Subflow: "pay"},
	} {
		g, _ := api.NewGate(api.Gate{Name: "chg", Timeout: 30, Change: c})
		_, _ = g.TickDecide(10, reg)
		state, err := g.TickDecide(40, reg)
		fmt.Printf("decide: %+v -> state=%s action=%s err=%v\n", c, state, g.LastAction(), err)
	}
}
