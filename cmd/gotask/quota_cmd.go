package main

import (
	"fmt"
	"strings"

	"gotask/internal/quota"
)

// runQuotaDemo 打印组内二层配额的完整对照报告。
func runQuotaDemo() {
	fmt.Println("================ 1. 单层共享：无优先级 vs 组内优先级 ================")
	cfg := quota.FlatProof()
	modes := []quota.Mode{quota.FlatFIFO, quota.FlatPrio}
	fmt.Printf("%-22s %-10s %-10s %-10s %-10s\n", "策略", "批量等待和", "批量最大", "实时等待", "实时最大")
	reps := map[quota.Mode]*quota.Report{}
	for _, m := range modes {
		r, err := quota.Run(cfg, m)
		if err != nil {
			panic(err)
		}
		reps[m] = r
		b, rt := r.PerClass[quota.ClassBatch], r.PerClass[quota.ClassRT]
		fmt.Printf("%-22s %-10d %-10d %-10d %-10d\n", m.String(), b.WaitSum, b.WaitMax, rt.WaitSum, rt.WaitMax)
	}
	fifoRT := reps[quota.FlatFIFO].PerClass[quota.ClassRT].WaitSum
	prioRT := reps[quota.FlatPrio].PerClass[quota.ClassRT].WaitSum
	fmt.Printf("=> 实时等待 %d / %d = %d 倍：优先级只缓解、不根治，必须再切一层配额\n\n",
		fifoRT, prioRT, fifoRT/prioRT)

	fmt.Println("================ 2. 二层切分可行区间扫描（组总量=10）================")
	fr := quota.Sweep(quota.SweepLoad(), quota.DefaultSLO())
	fmt.Printf("%-6s %-6s %-8s %-10s %-10s %s\n", "批量B", "实时R", "是否可行", "批量排空", "实时最大等待", "出局原因")
	for _, p := range fr.Points {
		mark := "可行"
		reason := ""
		if !p.OK {
			mark = "出局"
			reason = p.Reason
		}
		fmt.Printf("%-6d %-6d %-8s %-10d %-10d %s\n", p.BatchCap, p.RTCap, mark, p.BatchDrain, p.RTWaitMax, reason)
	}
	fmt.Printf("=> 组内配额分配区间：批量固有额度 B ∈ [%d, %d]（实时 R = 10-B 对应 [%d, %d]）\n\n",
		fr.BatchMin, fr.BatchMax, 10-fr.BatchMax, 10-fr.BatchMin)

	fmt.Println("================ 3. 区间两端等待差值核对 ================")
	base := quota.SweepLoad()
	run := func(b int) *quota.Report {
		r, err := quota.Run(quota.SplitConfig(base, b, quota.Split), quota.Split)
		if err != nil {
			panic(err)
		}
		return r
	}
	lo, li := run(3), run(4)
	fmt.Printf("左端 B=3(出局) -> B=4(入界)：批量最大等待 %d->%d（差 %d），排空 %d->%d（差 %d）；实时等待两端均为 %d\n",
		lo.PerClass[quota.ClassBatch].WaitMax, li.PerClass[quota.ClassBatch].WaitMax,
		lo.PerClass[quota.ClassBatch].WaitMax-li.PerClass[quota.ClassBatch].WaitMax,
		lo.PerClass[quota.ClassBatch].DrainAt, li.PerClass[quota.ClassBatch].DrainAt,
		lo.PerClass[quota.ClassBatch].DrainAt-li.PerClass[quota.ClassBatch].DrainAt,
		li.PerClass[quota.ClassRT].WaitMax)
	ri, ro := run(8), run(9)
	fmt.Printf("右端 B=8(入界) -> B=9(出局)：实时最大等待 %d->%d（翻倍），累计等待 %d->%d；批量排空两端均为 %d\n\n",
		ri.PerClass[quota.ClassRT].WaitMax, ro.PerClass[quota.ClassRT].WaitMax,
		ri.PerClass[quota.ClassRT].WaitSum, ro.PerClass[quota.ClassRT].WaitSum,
		ri.PerClass[quota.ClassBatch].DrainAt)

	fmt.Println("================ 4. 借调与回收（固定 B=5/R=5）================")
	bcfg := quota.BorrowLoad()
	fmt.Printf("%-22s %-10s %-10s %-10s %-10s %-10s\n", "策略", "批量等待和", "批量最大", "实时等待和", "实时最大", "批量排空")
	for _, m := range []quota.Mode{quota.Split, quota.SplitBorrow} {
		r, err := quota.Run(quota.SplitConfig(bcfg, 5, m), m)
		if err != nil {
			panic(err)
		}
		b, rt := r.PerClass[quota.ClassBatch], r.PerClass[quota.ClassRT]
		fmt.Printf("%-22s %-10d %-10d %-10d %-10d %-10d\n", m.String(), b.WaitSum, b.WaitMax, rt.WaitSum, rt.WaitMax, b.DrainAt)
		if r.Trace != "" {
			for _, line := range strings.Split(strings.TrimSuffix(r.Trace, "; "), "; ") {
				fmt.Printf("    %s\n", line)
			}
		}
	}
	fmt.Println("=> 批量空闲时 5 个空闲槽全部借给实时（t=21）；批量恢复后次 tick 全部回收（t=41），批量排空与不借调版一致")
}
