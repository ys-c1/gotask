package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"gotask/api"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: gotask demo|cancel")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "demo":
		demo()
	case "cancel":
		cancelDemo()
	default:
		fmt.Fprintln(os.Stderr, "usage: gotask demo|cancel")
		os.Exit(2)
	}
}

func demo() {
	ctx := context.Background()
	g := api.NewGraph()
	_ = g.Add(api.Step{Name: "fetch", Fn: func(context.Context) error { fmt.Println("  fetch"); return nil }})
	_ = g.Add(api.Step{Name: "clean", Deps: []string{"fetch"}, Fn: func(context.Context) error { fmt.Println("  clean"); return nil },
		Comp: func(context.Context) error { fmt.Println("  undo clean"); return nil }})
	_ = g.Add(api.Step{Name: "write", Deps: []string{"clean"}, Fn: func(ctx context.Context) error {
		return g.Write(ctx, func() error { fmt.Println("  write"); return nil })
	}, Effects: []string{"db.put"}})

	order, err := g.Topo()
	fmt.Println("topo:", order, "err:", err)
	run, err := g.Run(ctx, nil)
	fmt.Println("run done:", run.Done, "err:", err, "compensated:", g.Compensate(ctx, run.Done))
	fmt.Println("needs write checkpoint:", g.NeedsWriteCheckpoint())

	o := api.DefaultOptions()
	fmt.Println("delays:", api.Delays(o))
	fmt.Println("catchup:", api.PlanCatchUp(api.Plan{Every: 60, Catch: true, MaxRun: 3}, 0, 600))

	m, _ := api.NewGate(api.Gate{Name: "release", Timeout: 30})
	fmt.Println("gate:", m.Tick(10), "->", m.Tick(50))
}

// cancelDemo 演示取消的两种拦截：
//  1. 进入步骤前 —— 后续步骤不再被进入；
//  2. 写之前 —— 当前步骤已进入，但落笔前被拦下。
func cancelDemo() {
	ctx := context.Background()

	// 情形一：取消发生在 write 之前，write 不被进入。
	var effects []string
	g1 := api.NewGraph()
	c1 := api.NewCanceller(ctx)
	g1.Add(api.Step{Name: "cancel", Fn: func(context.Context) error {
		c1.Cancel() // 用户点了取消
		return nil
	}})
	g1.Add(api.Step{Name: "write", Deps: []string{"cancel"}, Effects: []string{"db.put"},
		Fn: func(c context.Context) error {
			return g1.Write(c, func() error { effects = append(effects, "db.put"); return nil })
		}})
	// 拓扑序 cancel -> write，取消先于 write 触发。
	run1, err1 := g1.Run(c1.Context(), nil)
	fmt.Println("[1] cancelled, stopped:", run1.Stopped, "effects:", effects, "err:", err1)

	// 情形二：write 已进入，取消在其内部、落笔之前到达。
	var effects2 []string
	g2 := api.NewGraph()
	c2 := api.NewCanceller(ctx)
	g2.Add(api.Step{Name: "write", Effects: []string{"db.put"}, Fn: func(c context.Context) error {
		// 模拟网络准备完成后、落笔前用户点了取消（另一 goroutine 传来的信号）。
		time.Sleep(2 * time.Millisecond)
		c2.Cancel()
		return g2.Write(c, func() error { effects2 = append(effects2, "db.put"); return nil })
	}})
	run2, err2 := g2.Run(c2.Context(), nil)
	fmt.Println("[2] entered write, interrupted:", run2.Interrupted, "effects:", effects2, "err:", err2)

	// 情形三：可中断等待——取消后立即返回，而不是等满 200ms。
	c3 := api.NewCanceller(ctx)
	start := time.Now()
	go func() { time.Sleep(5 * time.Millisecond); c3.Cancel() }()
	werr := api.Wait(c3.Context(), 200)
	fmt.Println("[3] wait returned in", time.Since(start).Round(time.Millisecond), "err:", werr)

	covered := g1.Stats().WriteBy
	fmt.Println("write-checkpoint passed writes by step:", covered,
		"needs:", g1.NeedsWriteCheckpoint())
	if len(effects)+len(effects2) > 0 {
		fmt.Println("FAIL: 取消后仍写入")
		os.Exit(1)
	}
}
