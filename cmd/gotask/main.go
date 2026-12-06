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
	_ = g.Add(api.Step{Name: "clean", Deps: []string{"fetch"}, Fn: func() error { fmt.Println("  clean"); return nil }})
	_ = g.Add(api.Step{Name: "archive", Deps: []string{"clean"}, Fn: func() error { fmt.Println("  archive"); return nil }})
	_ = g.Add(api.Step{Name: "write", Deps: []string{"archive"}, Fn: func() error { fmt.Println("  write"); return nil },
		Comp: func() error { fmt.Println("  undo write"); return nil }, NonReentrant: true})
	_ = g.Add(api.Step{Name: "pay", Deps: []string{"write"}, Fn: func() error { return nil }})
	order, err := g.Topo()
	fmt.Println("topo:", order, "err:", err)
	run, err := g.Run(nil)
	fmt.Println("run done:", run.Done, "err:", err, "compensated:", g.Compensate(run.Done))

	// 失败恢复：write 是唯一不可重入步，pay 失败后只补偿 write 再重试。
	done := []string{"fetch", "clean", "archive", "write"}
	for _, s := range []api.Strategy{api.CompensateFull, api.RetryOnly, api.CompensateThenRetry} {
		r, _ := api.Recover(g, done, "pay", s, true)
		fmt.Printf("  %-14s 补偿=%v 重跑=%v 重复=%d 占比=%.2f\n",
			s, r.Compensated, r.Retried, r.Repeated(), r.RepeatShare())
	}

	o := api.DefaultOptions()
	fmt.Println("delays:", api.Delays(o))
	fmt.Println("catchup:", api.PlanCatchUp(api.Plan{Every: 60, Catch: true, MaxRun: 3}, 0, 600))

	m, _ := api.NewGate(api.Gate{Name: "release", Timeout: 30})
	fmt.Println("gate:", m.Tick(10), "->", m.Tick(50))
}
