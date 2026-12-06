package main

import (
	"fmt"
	"os"

	"gotask/api"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: gotask [demo|postmortem]")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "demo":
		demo()
	case "postmortem":
		postmortem()
	default:
		fmt.Fprintf(os.Stderr, "未知子命令: %s\n", os.Args[1])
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

// postmortem 跑事故复盘对照：无回查旧策略 vs 带回查新策略。
func postmortem() {
	scenarios := api.PostmortemScenarios()

	// 必须回查的补偿集合：三步流里 order/debit/ship 都有外部副作用，
	// 其中失败步（debit）在补偿前强制回查。
	g := api.NewGraph()
	_ = g.Add(api.Step{Name: "order", Fn: func() error { return nil }, Comp: func() error { return nil }})
	_ = g.Add(api.Step{Name: "debit", Deps: []string{"order"}, Fn: func() error { return nil },
		Comp: func() error { return nil }})
	_ = g.Add(api.Step{Name: "ship", Deps: []string{"debit"}, Fn: func() error { return nil },
		Comp: func() error { return nil }})
	fmt.Println("必须回查的补偿集合（所有带外部副作用的步骤）:")
	for _, name := range api.ProbeSet(g) {
		fmt.Printf("  - %s\n", name)
	}
	fmt.Println("规则：失败步补偿前强制回查；已完成步逆序回滚；无回查入口的失败步直接进死信。")
	fmt.Println()

	legacy, legacyFindings := api.SimulateLegacy(scenarios)
	fixed, q, fixedFindings := api.SimulateFixed(scenarios)

	fmt.Println("================ 事故复盘对照（1000 个固定场景）================")
	fmt.Printf("场景配额：全程成功 600 | 失败但未生效 140 | 失败且已扣款 220 | 失败且状态不明 40\n\n")

	fmt.Println("【旧策略：补偿只遍历完成列表，失败步无回查入口】")
	fmt.Printf("  可证明账实不一致（半完成） : %4d 笔，占比 %.1f%%\n", legacy.HalfDone, legacy.InconsistencyRatio())
	fmt.Printf("  状态无法判定              : %4d 笔，占比 %.1f%%\n", legacy.Ambiguous, legacy.ManualRatio()-legacy.InconsistencyRatio())
	fmt.Printf("  运行时自动认领            : %4d 笔（%d 笔半完成全部静默，只能事后人工翻单）\n", 0, legacy.SilentHalfDone)
	fmt.Printf("  死信队列                  : 不存在\n")
	fmt.Printf("  事后对账能翻出            : %4d 笔（半完成 %d + 无法判定 %d）\n\n",
		len(legacyFindings), legacy.HalfDone, legacy.Ambiguous)

	fmt.Println("【新策略：失败步先回查，无法认领进死信，对账兜底】")
	fmt.Printf("  可证明账实不一致（半完成） : %4d 笔，占比 %.1f%%\n", fixed.HalfDone, fixed.InconsistencyRatio())
	fmt.Printf("  状态无法判定              : %4d 笔，占比 %.1f%%，全部进死信队列（队列深度 %d）\n",
		fixed.Ambiguous, fixed.ManualRatio(), q.OpenLen())
	fmt.Printf("  运行时静默半完成          : %4d 笔\n", fixed.SilentHalfDone)
	fmt.Printf("  对账任务识别              : %4d 笔，覆盖率 %.0f%%（每条定位到 run/step，无需翻单）\n",
		len(fixedFindings), fixed.Coverage())
	fmt.Printf("  人工处理前 Purge 删除     : %4d 笔（待处理死信受保护，清不掉）\n", purgeCount(q))
}

func purgeCount(q *api.DeadLetterQ) int {
	before := q.OpenLen()
	n := q.Purge()
	if q.OpenLen() != before {
		fmt.Fprintln(os.Stderr, "内部错误：Purge 误删了待处理死信")
		os.Exit(1)
	}
	return n
}
