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

	w, _ := api.OpenWaits(api.NewFileWaitStore("build/waits.json"))
	_, _ = w.Begin("order-1", "charge", "cb-charge-1", 30, 100)
	fmt.Println("waiting for:", w.Pending()[0].CallbackID, "deadline:", w.Pending()[0].Deadline)
	// 重启后新开 Manager，仍知道自己等的是谁。
	w2, _ := api.OpenWaits(api.NewFileWaitStore("build/waits.json"))
	woke, _ := w2.Callback("order-1", "charge", "cb-charge-1", 110)
	fmt.Println("resumed after restart:", woke, "pending:", len(w2.Pending()))
}
