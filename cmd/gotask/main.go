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

	// 两成一败，只改完成顺序：旧规则 last-wins 的结论会翻转。
	bs := func(order [3]int) []api.BranchResult {
		names := [3]string{"alpha", "beta", "gamma"}
		states := [3]api.BranchState{api.BranchSucceeded, api.BranchSucceeded, api.BranchFailed}
		var out []api.BranchResult
		for i := range names {
			out = append(out, api.BranchResult{Name: names[i], State: states[i], Seq: order[i]})
		}
		return out
	}
	for _, rule := range api.MergeRules() {
		for _, order := range [][3]int{{0, 1, 2}, {0, 2, 1}} {
			o, _ := api.MergeBranches(rule, bs(order))
			fmt.Printf("merge %-8s order=%v -> %-9s 失败=%v 重跑=%v 补算=%v\n",
				rule, order, o.Status, o.Failed, o.Retry, o.Recalculate)
		}
	}
}
