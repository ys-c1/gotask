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

	// 优先级老化演示：高优 P=10、低优 P=1；α=0.05 点/秒，有效分封顶在高优档 10。
	// 低优已等待 7200s（老化分被抬到 10），全新高优同刻到达（基础分 10），
	// 同分按入队先后裁决，老低优先跑——无老化时低优会被持续有货的高优无限压住。
	q := api.NewPriorityQueue(api.CeilingAgingConfig(0.05, 10))
	q.Push(api.AgingItem{ID: "low-batch-09:00", Class: "low", Priority: 1, EnqueuedAt: 0})
	q.Push(api.AgingItem{ID: "high-online-11:00", Class: "high", Priority: 10, EnqueuedAt: 7200})
	now := 7200
	for q.Len() > 0 {
		it := q.Pop(now)
		fmt.Printf("aging pick: %s (class=%s base=%d wait=%ds score=%.2f)\n",
			it.ID, it.Class, it.Priority, now-it.EnqueuedAt,
			api.CeilingAgingConfig(0.05, 10).Score(it.Priority, now-it.EnqueuedAt))
	}
	fmt.Println("aging range report: go run ./cmd/agingsim")
}
