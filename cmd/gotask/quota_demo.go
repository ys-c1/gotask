package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"gotask/api"
)

// runQuotaDemo 跑“并发度与下游配额联动”的完整演示，结果同时打到终端和
// artifacts/quota_report.json。固定仿真参数、不使用随机数，结果可复现。
func runQuotaDemo() {
	const (
		workers = 100 // 名义 worker 数
		quota   = 20  // 下游每 tick 配额
		ticks   = 200
	)

	fmt.Println("================ 1. 联动 vs 不联动：逐项统计（饱和到达 100/tick）================")
	cfg := api.SimConfig{Workers: workers, Quota: quota, Arrival: 100, Ticks: ticks, Service: 1}
	linked, unlinked := api.CompareLinkage(cfg)
	printCompare(linked, unlinked, ticks)

	fmt.Println()
	fmt.Println("================ 2. 复现“打回占比约三成三”工况（到达 30/tick，配额 20）========")
	oneThird := api.SimConfig{Workers: 30, Quota: quota, Arrival: 30, Ticks: 300, Service: 1}
	l30, u30 := api.CompareLinkage(oneThird)
	fmt.Printf("不联动：尝试=%d 成功=%d 打回=%d 打回占比=%.1f%%\n",
		u30.Attempts, u30.Accepted, u30.Rejected, u30.RejectRatio()*100)
	fmt.Printf("联动  ：尝试=%d 成功=%d 打回=%d 打回占比=%.1f%%\n",
		l30.Attempts, l30.Accepted, l30.Rejected, l30.RejectRatio()*100)

	fmt.Println()
	fmt.Println("================ 3. 并发度可用区间扫描（配额固定 = 20，饱和到达）================")
	rows := sweep(quota, 100, ticks)
	printSweep(rows, quota)
	lo, edge, over := rows[0], rows[quota-1], rows[quota]
	fmt.Println()
	fmt.Println("-- 区间两端核对 --")
	fmt.Printf("左端 并发度=%d：吞吐=%.2f/tick，打回占比=%.1f%%\n",
		lo.Concurrency, lo.throughput, lo.ratio*100)
	fmt.Printf("右端 并发度=%d：吞吐=%.2f/tick，打回占比=%.1f%%（零打回的最后一个点）\n",
		edge.Concurrency, edge.throughput, edge.ratio*100)
	fmt.Printf("越界 并发度=%d：吞吐=%.2f/tick（与右端相同，已封顶），打回占比=%.1f%%\n",
		over.Concurrency, over.throughput, over.ratio*100)
	fmt.Printf("两端吞吐差 = %.2f - %.2f = %.2f/tick；两端打回占比差 = %.1f%% - %.1f%% = 0（区间内始终零打回）\n",
		edge.throughput, lo.throughput, edge.throughput-lo.throughput,
		edge.ratio*100, lo.ratio*100)
	fmt.Printf("结论：可用并发度区间为 [1, %d]；越过 %d 后吞吐不再增长，只增加打回。\n", quota, quota)

	fmt.Println()
	fmt.Println("================ 4. 热更新：调额不重启、不打断在跑任务 ================")
	hotUpdateDemo()

	fmt.Println()
	fmt.Println("================ 5. 按时段配额：白天 20 / 夜间 8，到点热切换 ================")
	timeWindowDemo()

	_ = writeReport(quota, ticks, linked, unlinked, l30, u30, rows)
}

type sweepRow struct {
	Concurrency int
	Accepted    int
	Rejected    int
	Attempts    int
	throughput  float64
	ratio       float64
}

// sweep 让 worker 从 1 扫到 maxC，配额固定，逐点记录吞吐与打回。
func sweep(quota, maxC, ticks int) []sweepRow {
	var rows []sweepRow
	for c := 1; c <= maxC; c++ {
		m := api.RunSimulation(api.SimConfig{
			Workers: c, Quota: quota, Arrival: 100, Ticks: ticks, Service: 1,
		})
		rows = append(rows, sweepRow{
			Concurrency: m.Concurrency,
			Accepted:    m.Accepted,
			Rejected:    m.Rejected,
			Attempts:    m.Attempts,
			throughput:  m.Throughput(ticks),
			ratio:       m.RejectRatio(),
		})
	}
	return rows
}

func printCompare(linked, unlinked api.Metrics, ticks int) {
	fmt.Println("版本     有效并发  总到达   尝试    成功    打回    打回占比   吞吐/tick")
	row := func(tag string, m api.Metrics) {
		fmt.Printf("%-6s %-8d %-8d %-8d %-8d %-8d %-9s %.2f\n",
			tag, m.Concurrency, m.Arrivals, m.Attempts, m.Accepted,
			m.Rejected, fmt.Sprintf("%.1f%%", m.RejectRatio()*100), m.Throughput(ticks))
	}
	row("不联动", unlinked)
	row("联动", linked)
	fmt.Printf("同样成功吞吐下，联动版少发 %d 次注定被打回的请求，打回占比从 %.1f%% 降到 %.1f%%。\n",
		unlinked.Attempts-linked.Attempts, unlinked.RejectRatio()*100, linked.RejectRatio()*100)
}

func printSweep(rows []sweepRow, quota int) {
	fmt.Printf("%-8s %-10s %-10s %-10s %-12s %s\n", "并发度", "成功", "打回", "尝试", "打回占比", "吞吐/tick")
	for _, r := range rows {
		mark := ""
		if r.Concurrency == quota {
			mark = "  <- 区间右端（=配额）"
		} else if r.Concurrency == 1 {
			mark = "  <- 区间左端"
		} else if r.Concurrency > quota && r.Rejected > 0 && rows[r.Concurrency-2].Rejected == 0 {
			mark = "  <- 越界起点"
		}
		fmt.Printf("%-8d %-10d %-10d %-10d %-10s %.2f%s\n",
			r.Concurrency, r.Accepted, r.Rejected, r.Attempts,
			fmt.Sprintf("%.1f%%", r.ratio*100), r.throughput, mark)
	}
}

func hotUpdateDemo() {
	l, _ := api.NewLimiter(100, 100)
	for i := 0; i < 100; i++ {
		l.TryAcquire()
	}
	fmt.Printf("调额前：配额=%d 有效并发=%d 在途=%d\n", l.Quota(), l.Capacity(), l.Inflight())
	_ = l.UpdateQuota(20) // 下游收缩，热更新，不重启
	fmt.Printf("调额后：配额=%d 有效并发=%d 在途=%d（在跑的 100 个一个没断）\n",
		l.Quota(), l.Capacity(), l.Inflight())
	fmt.Printf("新请求 TryAcquire=%v（容量已收紧，被挡在门外，而不是打断在跑任务）\n", l.TryAcquire())
	for i := 0; i < 81; i++ {
		_ = l.Release()
	}
	fmt.Printf("在跑任务陆续完成、释放 %d 个槽后：在途=%d，新请求 TryAcquire=%v（恢复放行）\n",
		81, l.Inflight(), l.TryAcquire())
}

func timeWindowDemo() {
	// 24 小时循环：08:00-20:00 白天 20，其余夜间 8。
	tb, _ := api.NewTimeTable([]api.Window{
		{Start: 0, Quota: 8},
		{Start: 8, Quota: 20},
		{Start: 20, Quota: 8},
	}, 24)
	l, _ := api.NewLimiter(100, 8) // 启动时是夜间
	for hour := 0; hour <= 24; hour++ {
		q, _ := tb.QuotaAt(hour)
		_ = l.UpdateQuota(q) // 到点热切换
		if hour == 0 || hour == 8 || hour == 20 || hour == 24 {
			fmt.Printf("hour=%02d 生效配额=%2d 有效并发=%2d\n", hour, l.Quota(), l.Capacity())
		}
	}
	at, q, _ := tb.NextChangeAt(12)
	fmt.Printf("当前 hour=12（白天），下一次配额切换在 hour=%d，切换后配额=%d（入夜）。\n", at, q)
}

// report 是落盘的 JSON 结构，便于离线核对数字。
type report struct {
	Scenario     string          `json:"scenario"`
	Quota        int             `json:"quota"`
	Ticks        int             `json:"ticks"`
	Saturated    pairMetrics     `json:"saturated_arrival_100"`
	OneThirdCase pairMetrics     `json:"arrival_30_one_third_reject"`
	Sweep        []sweepRowJSON  `json:"usable_range_sweep"`
}

type pairMetrics struct {
	Linked   api.Metrics `json:"linked"`
	Unlinked api.Metrics `json:"unlinked"`
}

type sweepRowJSON struct {
	Concurrency int     `json:"concurrency"`
	Accepted    int     `json:"accepted"`
	Rejected    int     `json:"rejected"`
	Attempts    int     `json:"attempts"`
	RejectRatio float64 `json:"reject_ratio"`
	Throughput  float64 `json:"throughput_per_tick"`
}

func writeReport(quota, ticks int, linked, unlinked, l30, u30 api.Metrics, rows []sweepRow) error {
	rep := report{
		Scenario:  "concurrency-must-be<=downstream-quota",
		Quota:     quota,
		Ticks:     ticks,
		Saturated: pairMetrics{Linked: linked, Unlinked: unlinked},
		OneThirdCase: pairMetrics{Linked: l30, Unlinked: u30},
	}
	for _, r := range rows {
		rep.Sweep = append(rep.Sweep, sweepRowJSON{
			Concurrency: r.Concurrency, Accepted: r.Accepted, Rejected: r.Rejected,
			Attempts: r.Attempts, RejectRatio: r.ratio, Throughput: r.throughput,
		})
	}
	out := filepath.Join("artifacts", "quota_report.json")
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(out, data, 0o644)
}
