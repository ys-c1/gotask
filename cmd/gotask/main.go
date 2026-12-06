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

	points := []api.Checkpoint{
		{ID: "latest-half", At: 95, Healthy: false, Completeness: 0.77, Steps: 8},
		{ID: "healthy-gap", At: 90, Healthy: true, Completeness: 0.77, Steps: 7},
		{ID: "safe", At: 80, Healthy: true, Completeness: 1, Steps: 6},
	}
	con := api.RecoverCon{MinCompleteness: 0.9, MaxStaleness: 100}
	if p, ok := api.PickRecovery(points, con, 100); ok {
		fmt.Println("recover pick:", p.ID)
	}
	cmp := api.CompareRecovery(points, con, 100, 10, 2)
	fmt.Printf("recover compare: time-only gap=%.2f rollback=%d | safe gap=%.2f rollback=%d | gap-=%.2f rollback+=%d\n",
		cmp.TimeOnly.Gap, cmp.TimeOnly.Rollback, cmp.Safe.Gap, cmp.Safe.Rollback,
		cmp.GapReduction, cmp.ExtraRollback)
	for _, n := range []int{10, 50, 200} {
		d, _ := api.CheckpointDensity(n, 10)
		fmt.Printf("density(%d steps): %+v\n", n, d)
	}
}
