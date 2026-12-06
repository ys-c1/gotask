package main

import (
	"fmt"
	"os"

	"gotask/api"
	"gotask/internal/lock"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: gotask demo|sim")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "demo":
		demo()
	case "sim":
		sim()
	default:
		fmt.Fprintln(os.Stderr, "usage: gotask demo|sim")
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

func sim() {
	cfg := lock.Sim{Tasks: 1000, CrashP: 0.19, Work: 20, Lease: lock.NoLease, RenewEvery: 5, Seed: 7}
	noLease := lock.Simulate(cfg)
	cfg.Lease = 15
	leased := lock.Simulate(cfg)

	fmt.Println("两版逐条统计（1000 任务，崩溃概率 0.19）:")
	fmt.Printf("  无租期: 完成 %d  卡死 %d  卡住占比 %.1f%%\n",
		noLease.Done, noLease.Stuck, noLease.StuckRatio()*100)
	fmt.Printf("  有租期: 完成 %d  卡死 %d  崩溃 %d 次全部恢复，旧实例复活被 fencing 拦下 %d 次，恢复总耗时 %d tick\n",
		leased.Done, leased.Stuck, leased.Crashed, leased.Preempted, leased.RecoverWait)

	min, max, _ := lock.Bounds(cfg.RenewEvery, 10, 60)
	fmt.Printf("租期可用区间 [%d, %d]（续期间隔 %d + 最大停顿 %d；可容忍恢复耗时 %d）\n",
		min, max, cfg.RenewEvery, 10, 60)
	fp, waitMin := lock.Check(min, cfg.RenewEvery, 10)
	_, waitMax := lock.Check(max, cfg.RenewEvery, 10)
	fmt.Printf("  下界 %d: 误抢=%v 恢复耗时 %d；上界 %d: 恢复耗时 %d；两端差值 %d tick\n",
		min, fp, waitMin, max, waitMax, waitMax-waitMin)
}
