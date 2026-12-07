package main

import (
	"flag"
	"fmt"
	"os"

	"gotask/api"
)

// runIsolation 跑回填–实时隔离对照并把报告写入 artifacts。
func runIsolation(args []string) int {
	fs := flag.NewFlagSet("isolation", flag.ContinueOnError)
	seed := fs.Int64("seed", 20261208, "确定性随机种子")
	out := fs.String("out", "artifacts", "报告输出目录")
	quick := fs.Bool("quick", false, "使用小扫描网格（快速核对）")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	grid := api.IsolationDefaultGrid()
	if *quick {
		grid = api.IsolationQuickGrid()
	}
	fmt.Printf("== 回填-实时隔离对照：seed=%d quick=%v grid=%d 窗口组合 ==\n",
		*seed, *quick, len(grid.FlowWindows)*len(grid.SummaryWindows)*len(grid.JitterAdd)*len(grid.Seeds))

	rpt := api.IsolationBuildReport(*seed, grid)
	mdPath, jsonPath, err := api.IsolationWriteReports(*out, rpt)
	if err != nil {
		fmt.Fprintln(os.Stderr, "写报告失败:", err)
		return 1
	}

	fmt.Println("\n-- 标定复现（不隔离）--")
	c := rpt.Calibration
	fmt.Printf("现场实测覆盖占比 %.0f%% / 延迟 %ds；模型 %d 种子均值 %.2f%%（canonical %.2f%%）；流水覆盖延迟均值 %.0fs，全表混合 %.0fs\n",
		c.ObservedRatio*100, c.ObservedDelaySec, len(c.Seeds), c.MeanMeasuredRatio*100,
		c.CanonicalRatio*100, c.FlowDelayMeanSec, c.MeanClobberDelaySec)

	fmt.Println("\n-- 两版对照（canonical seed）--")
	labels := map[api.IsolationMode]string{
		api.IsolationUnisolated: "不隔离      ",
		api.IsolationWindowOnly: "仅窗口消融  ",
		api.IsolationQueueOnly:  "仅队列消融  ",
		api.IsolationIsolated:   "完整隔离    ",
	}
	for _, r := range rpt.Comparison {
		fmt.Printf("  %s 覆盖 %4d/%d = %5.2f%%  跳过BF=%4d  排队=%4d(峰深%3d)  端到端=%5ds  覆盖延迟均值=%6.0fs\n",
			labels[r.Mode], r.Overwritten, r.LiveTotal, r.OverwriteRatio*100,
			r.BfSkippedByWindow, r.Queued, r.MaxQueueDepth, r.ElapsedSec, r.ClobberDelayMeanSec)
	}
	rb := rpt.Robust
	fmt.Printf("  抗抖推荐  覆盖 %4d/%d = %5.2f%%  跳过BF=%4d  排队=%4d(峰深%3d)  端到端=%5ds  (W_flow=%d W_summary=%d)\n",
		rb.Overwritten, rb.LiveTotal, rb.OverwriteRatio*100, rb.BfSkippedByWindow,
		rb.Queued, rb.MaxQueueDepth, rb.ElapsedSec, rpt.Sweep.RecommendedFlow, rpt.Sweep.RecommendedSummary)

	fmt.Println("\n-- 回填须避开的窗口（T0 =", rpt.Anchor, "）--")
	for _, w := range rpt.Windows {
		fmt.Printf("  %-18s %-7s W=%5ds  数据时间 %s ~ %s  闸门 %s ~ %s\n",
			w.Table, string(w.Tier), w.WindowSec,
			api.IsolationClock(w.DataFrom), api.IsolationClock(w.DataTo),
			api.IsolationClock(w.WallFrom), api.IsolationClock(w.WallTo))
	}

	fmt.Println("\n-- 抖动扫描结论 --")
	fmt.Printf("  全 envelope 归零的最小分级窗口：流水 W=%ds，汇总 W=%ds；WindowGrid 归零组合 %d/%d\n",
		rpt.Sweep.RecommendedFlow, rpt.Sweep.RecommendedSummary,
		zeroCells(rpt.Sweep.WindowGrid), len(rpt.Sweep.WindowGrid))
	for _, j := range rpt.Sweep.JitterCurve {
		fmt.Printf("  额外抖动 ±%4ds：不隔离峰值 %.2f%%(%d条) -> 隔离峰值 %.2f%%(%d条)\n",
			j.JitterAddSec, j.UnisolatedPeakRatio*100, j.UnisolatedPeakCount,
			j.IsolatedPeakRatio*100, j.IsolatedPeakCount)
	}

	fmt.Println("\n报告已写出：")
	fmt.Println("  ", mdPath)
	fmt.Println("  ", jsonPath)
	return 0
}

func zeroCells(rows []api.IsolationWindowRow) int {
	n := 0
	for _, r := range rows {
		if r.Zero {
			n++
		}
	}
	return n
}
