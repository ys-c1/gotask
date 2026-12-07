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

	// 双向兼容与回滚窗口演示。
	w, _ := api.NewRollbackWindow(api.Version{Major: 2, Minor: 6}, 2)
	reg, _ := api.NewRegistry(w, []api.Field{
		{Name: "id", Bytes: 8, Introduced: api.Version{Major: 2, Minor: 0}},
		{Name: "payload", Bytes: 64, Introduced: api.Version{Major: 2, Minor: 0},
			DeprecatedAt: api.Version{Major: 2, Minor: 4},
			TightenAt:    api.Version{Major: 2, Minor: 5},
			RemoveAt:     api.Version{Major: 2, Minor: 8}},
		{Name: "trace", Bytes: 16, Introduced: api.Version{Major: 2, Minor: 2}},
	})
	fmt.Println("bidirectional 2.4 reads 2.6:",
		api.Bidirectional(api.Version{Major: 2, Minor: 4}, w, api.Version{Major: 2, Minor: 6}))
	size, _ := reg.SizeAt(api.Version{Major: 2, Minor: 6})
	fmt.Println("record size @2.6:", size.Total, "bytes")
}
