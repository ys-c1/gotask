// Command backfillsim 跑补跑上限的区间推导与两端核对，输出 Markdown 报告。
//
//	go run ./cmd/backfillsim                 # 打印报告
//	go run ./cmd/backfillsim -out x.json     # 同时写机器可读 JSON
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"gotask/internal/backfill"
	"gotask/internal/model"
)

// jsonReport 是 -out 写出的机器可读结果。
type jsonReport struct {
	Config struct {
		CycleSec         int `json:"cycle_sec"`
		Lanes            int `json:"lanes"`
		ServiceSec       int `json:"service_sec"`
		OutageSec        int `json:"outage_sec"`
		MissingBudget    int `json:"missing_budget"`
		PeakBudgetSec    int `json:"peak_budget_sec"`
		SaturationBudget int `json:"saturation_budget"`
	} `json:"config"`
	Ablation []struct {
		Policy       string  `json:"policy"`
		Rounds       int     `json:"rounds"`
		Waves        int     `json:"waves"`
		PeakSec      int     `json:"peak_sec"`
		Saturated    int     `json:"saturated"`
		Missing      int     `json:"missing"`
		Completeness float64 `json:"completeness"`
	} `json:"ablation"`
	Range struct {
		DesignMissed int    `json:"design_missed"`
		Min          int    `json:"min"`
		Max          int    `json:"max"`
		Recommend    int    `json:"recommend"`
		Error        string `json:"error,omitempty"`
	} `json:"range"`
	Endpoints []struct {
		Bound         string  `json:"bound"`
		Cap           int     `json:"cap"`
		PeakSec       int     `json:"peak_sec"`
		Saturated     int     `json:"saturated"`
		Missed        int     `json:"missed"`
		Backfilled    int     `json:"backfilled"`
		Missing       int     `json:"missing"`
		Completeness  float64 `json:"completeness"`
		FullDays      int     `json:"full_days"`
		Days          int     `json:"days"`
		DesignMissing int     `json:"design_missing"`
	} `json:"endpoints"`
	Scenarios []struct {
		Name         string  `json:"name"`
		OutageSec    int     `json:"outage_sec"`
		Days         int     `json:"days"`
		Missed       int     `json:"missed"`
		Backfilled   int     `json:"backfilled"`
		Missing      int     `json:"missing"`
		Completeness float64 `json:"completeness"`
		PeakSec      int     `json:"peak_sec"`
		Saturated    int     `json:"saturated"`
	} `json:"cap_sweep"`
	Ledger struct {
		DayKey      string `json:"day_key"`
		Missed      int    `json:"missed"`
		Backfilled  int    `json:"backfilled"`
		Skipped     int    `json:"skipped"`
		Shortfall   int    `json:"shortfall"`
		Unexplained int    `json:"unexplained"`
	} `json:"ledger_demo"`
}

func main() {
	out := flag.String("out", "", "把完整结果写成 JSON 到该路径")
	flag.Parse()

	c := backfill.DefaultRangeConfig()
	scenarios := backfill.CanonicalScenarios()
	ablation := backfill.Ablation()
	lo, hi, rangeErr := c.Bounds()
	rec, recErr := c.Recommend()
	ep, endErr := backfill.Endpoints(c, scenarios)

	// 账本演示：设计停机全量补齐一大段，与上限截断后的补跑记录对账。
	demo := ledgerDemo(c)

	printHeader(c)
	printAblation(ablation)
	printRange(c, lo, hi, rangeErr, rec, recErr)
	if endErr != nil {
		fmt.Println("两端核对失败：", endErr)
	} else {
		printEndpoints(ep)
		printSweep(c, scenarios)
	}
	printLedger(demo)

	if *out != "" {
		if err := writeJSON(*out, c, ablation, lo, hi, rec, rangeErr, endErr, ep, scenarios, demo); err != nil {
			fmt.Fprintln(os.Stderr, "写 JSON 失败：", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "已写 %s\n", *out)
	}
}

func printHeader(c backfill.RangeConfig) {
	fmt.Println("# 补跑上限区间推导与两端核对（gotask）")
	fmt.Printf("\n标定：调度周期 %d 分钟；下游 %d 条并行通道、每轮占用 %d 秒（%s）；"+
		"设计停机 %d 小时。\n",
		c.Cycle/60, c.Lanes, c.ServiceSec, dur(c.ServiceSec), c.DesignOutageSec/3600)
	fmt.Printf("预算：设计停机最多放弃 %d 轮；单业务日峰值堆积 ≤ %s；全通道打满 ≤ %d 次。\n\n",
		c.MissingBudget, dur(c.PeakBudgetSec), c.SaturationBudget)
}

func printAblation(rows []backfill.AblationRow) {
	fmt.Println("## 1. 全量补齐 vs 只补最后一轮（同一业务日）")
	fmt.Println()
	fmt.Println("| 策略 | 补跑轮次 | 下游波数 | 峰值堆积时长 | 全通道打满 | 数据缺口 | 完整度 |")
	fmt.Println("|---|---:|---:|---:|---:|---:|---:|")
	for _, r := range rows {
		fmt.Printf("| %s | %d | %d | %s | %d | %d | %.0f%% |\n",
			r.Policy, r.Rounds, r.Waves, dur(r.PeakSec), r.Saturated, r.Missing, r.Completeness*100)
	}
	fmt.Printf("\n峰值堆积时长之比：全量补齐 / 只补最后一轮 = **%.0f×**。"+
		"全量补齐没有缺口但把下游压到峰值；只补最后一轮恢复极快"+
		"却让 %d 轮数据成为缺口——补跑量必须在上限内取舍。\n\n",
		backfill.BacklogRatio(), rows[1].Missing)
}

func printRange(c backfill.RangeConfig, lo, hi int, rangeErr error, rec int, recErr error) {
	fmt.Println("## 2. 补跑上限区间")
	fmt.Println()
	if rangeErr != nil {
		fmt.Println("区间为空：", rangeErr)
		fmt.Println()
		return
	}
	fmt.Printf("- 设计停机错过轮次 N = %d（%d 小时 / %d 分钟）。\n", c.DesignMissed(), c.DesignOutageSec/3600, c.Cycle/60)
	fmt.Printf("- 下限 Min = N − 完整性预算 = %d − %d = **%d**轮/业务日（最多留下 %d 轮缺口）。\n",
		c.DesignMissed(), c.MissingBudget, lo, c.MissingBudget)
	fmt.Printf("- 上限 Max = **%d**轮/业务日（仍满足峰值 ≤ %s、打满 ≤ %d 次；再大一档即超预算）。\n",
		hi, dur(c.PeakBudgetSec), c.SaturationBudget)
	if recErr == nil {
		fmt.Printf("- 推荐默认 = **%d**轮/业务日（下界上方一档，给两项目标都留裕量）。\n", rec)
	}
	fmt.Printf("\n**上限区间：`MaxRun ∈ [%d, %d]`（按业务日生效，不是整个停机一次性的全局上限）。**"+
		"超过 Max 会把单日恢复压到多一波、打满次数超出看板现状；低于 Min 会把每次停机的缺口扩大到"+
		"%d 轮以上。\n\n", lo, hi, c.MissingBudget)
}

func printEndpoints(ep *backfill.EndpointCheck) {
	fmt.Println("## 3. 区间两端核对：下游压力 vs 数据完整性（跨 6/12/24/48 小时停机）")
	fmt.Println()
	fmt.Println("| 端点 | 每业务日上限 | 最坏峰值堆积 | 最坏打满次数 | 错过轮次 | 实际补跑 | 缺口轮次 | 完整度 | 完整业务日 |")
	fmt.Println("|---|---:|---:|---:|---:|---:|---:|---:|---:|")
	for _, b := range []backfill.RangeBound{ep.Lo, ep.Hi} {
		label := "下限端"
		if b.Cap == ep.Hi.Cap {
			label = "上限端"
		}
		fmt.Printf("| %s | %d | %s | %d | %d | %d | %d | %.1f%% | %d/%d |\n",
			label, b.Cap, dur(b.PeakSec), b.Saturated, b.Missed, b.Backfilled, b.Missing,
			b.Completeness*100, b.FullDays, b.Days)
	}
	fmt.Println()
	fmt.Println("两端差值（上限端 − 下限端）：")
	fmt.Printf("- 数据完整性：缺口轮次 %+d，完整度 %+.1f 个百分点，完整业务日 %+d 天；\n",
		ep.Hi.Missing-ep.Lo.Missing, (ep.Hi.Completeness-ep.Lo.Completeness)*100, ep.Hi.FullDays-ep.Lo.FullDays)
	if ep.Hi.PeakSec > 0 {
		fmt.Printf("- 下游压力：最坏峰值堆积 %+s，最坏打满次数 %+d。\n",
			dur(ep.Hi.PeakSec-ep.Lo.PeakSec), ep.Hi.Saturated-ep.Lo.Saturated)
	}
	fmt.Println()
	fmt.Println("即：**上限每放宽一档，换来的是每次停机少留的缺口；代价是单日恢复多一波、峰值堆积更长。**" +
		"两端都严格落在同一组预算内，区间外任一端都会至少违反一项（上限超打满/峰值，下限超缺口预算）。")
	fmt.Println()
}

func printSweep(c backfill.RangeConfig, scenarios []backfill.Scenario) {
	fmt.Println("## 4. 全上限扫描（同一组停机情景）")
	fmt.Println()
	fmt.Println("| 每业务日上限 | 总错过 | 总补跑 | 总缺口 | 完整度 | 最坏峰值 | 最坏打满 |")
	fmt.Println("|---:|---:|---:|---:|---:|---:|---:|")
	for cap := 1; cap <= 12; cap++ {
		res, err := backfill.Evaluate(c, scenarios, cap)
		if err != nil {
			continue
		}
		fmt.Printf("| %d | %d | %d | %d | %.1f%% | %s | %d |\n",
			cap, res.Missed, res.Backfilled, res.Missing, res.Completeness*100,
			dur(res.WorstPeakSec), res.WorstSaturated)
	}
	fmt.Println()
	fmt.Println("扫描形状：上限升到 8 轮时完整度仍在抬升、峰值恰为 40 分钟、打满恰为 2 次；" +
		"升到 9 轮后打满次数变为 3，压力开始超出看板现状，而上限继续抬高换来的完整度增益逐渐变小。" +
		"停机越长，全量补齐的峰值越离谱：24 小时停机首个业务日错过 23 轮（8 波、1h46m40s），" +
		"48 小时的中间业务日错过 29 轮（10 波、2h13m20s），这就是“停机越久恢复越慢”的直接来源；" +
		"有上限 8 时峰值被钉在 40 分钟，与停机时长无关。")
	fmt.Println()
}

// ledgerDemo 建一个“按上限补跑并落账”的演示。
func ledgerDemo(c backfill.RangeConfig) backfill.Recon {
	lastRun := 4 * 3600
	now := lastRun + c.DesignOutageSec
	bs, err := backfill.Split(model.Plan{Every: c.Cycle, Catch: true, MaxRun: 6}, lastRun, now, 0, backfill.DaySec)
	if err != nil || len(bs) == 0 {
		return backfill.Recon{}
	}
	l := backfill.NewLedger()
	for _, b := range bs {
		// 如约完成落账：记录该业务日错过几轮、实际补了几轮、放弃几轮。
		_ = l.Record(backfill.NewEntryFromBatch(b))
	}
	return backfill.Reconcile(bs, l)
}

func printLedger(r backfill.Recon) {
	fmt.Println("## 5. 补跑账本（记录“补了几轮”才能对账）")
	fmt.Println()
	if len(r.Rows) == 0 {
		fmt.Println("账本演示无数据。")
		return
	}
	fmt.Println("| 业务日 | 计划错过 | 实际补跑 | 主动放弃 | 缺口 | 账目解释不了的缺口 | 完整 |")
	fmt.Println("|---|---:|---:|---:|---:|---:|---|")
	for _, row := range r.Rows {
		fmt.Printf("| %s | %d | %d | %d | %d | %d | %v |\n",
			row.DayKey, row.Expected, row.Backfilled, row.Skipped, row.Shortfall, row.Unexplained, row.Complete())
	}
	fmt.Printf("\n汇总：错过 %d 轮，实际补跑 %d 轮，主动放弃 %d 轮，缺口 %d 轮；账目自洽=%v。\n\n",
		r.Totals.Missed, r.Totals.Backfilled, r.Totals.Skipped, r.Short, r.OK)
	fmt.Println("若调度器只记“计划补 7 轮”而不记实际补成的轮次，上限截断与中途失败都会消失在账面上；" +
		"记账后每个业务日的缺口都能与计划相减得到，对账时缺口不再需要靠人猜。")
}

// dur 把秒渲染成便于阅读的时长。
func dur(sec int) string {
	if sec < 0 {
		sec = -sec
	}
	switch {
	case sec >= 3600:
		return fmt.Sprintf("%dh%02dm", sec/3600, (sec%3600)/60)
	case sec >= 60:
		return fmt.Sprintf("%dm%02ds", sec/60, sec%60)
	default:
		return fmt.Sprintf("%ds", sec)
	}
}

func writeJSON(path string, c backfill.RangeConfig, ablation []backfill.AblationRow,
	lo, hi, rec int, rangeErr, endErr error, ep *backfill.EndpointCheck,
	scenarios []backfill.Scenario, demo backfill.Recon) error {
	var jr jsonReport
	jr.Config.CycleSec = c.Cycle
	jr.Config.Lanes = c.Lanes
	jr.Config.ServiceSec = c.ServiceSec
	jr.Config.OutageSec = c.DesignOutageSec
	jr.Config.MissingBudget = c.MissingBudget
	jr.Config.PeakBudgetSec = c.PeakBudgetSec
	jr.Config.SaturationBudget = c.SaturationBudget

	for _, r := range ablation {
		jr.Ablation = append(jr.Ablation, struct {
			Policy       string  `json:"policy"`
			Rounds       int     `json:"rounds"`
			Waves        int     `json:"waves"`
			PeakSec      int     `json:"peak_sec"`
			Saturated    int     `json:"saturated"`
			Missing      int     `json:"missing"`
			Completeness float64 `json:"completeness"`
		}{r.Policy, r.Rounds, r.Waves, r.PeakSec, r.Saturated, r.Missing, r.Completeness})
	}
	jr.Range.DesignMissed = c.DesignMissed()
	if rangeErr != nil {
		jr.Range.Error = rangeErr.Error()
	} else {
		jr.Range.Min, jr.Range.Max, jr.Range.Recommend = lo, hi, rec
	}
	if endErr == nil && ep != nil {
		for _, b := range []backfill.RangeBound{ep.Lo, ep.Hi} {
			jr.Endpoints = append(jr.Endpoints, struct {
				Bound         string  `json:"bound"`
				Cap           int     `json:"cap"`
				PeakSec       int     `json:"peak_sec"`
				Saturated     int     `json:"saturated"`
				Missed        int     `json:"missed"`
				Backfilled    int     `json:"backfilled"`
				Missing       int     `json:"missing"`
				Completeness  float64 `json:"completeness"`
				FullDays      int     `json:"full_days"`
				Days          int     `json:"days"`
				DesignMissing int     `json:"design_missing"`
			}{"lower", b.Cap, b.PeakSec, b.Saturated, b.Missed, b.Backfilled, b.Missing,
				b.Completeness, b.FullDays, b.Days, b.DesignMissing})
		}
	}
	for cap := 1; cap <= 12; cap++ {
		res, err := backfill.Evaluate(c, scenarios, cap)
		if err != nil {
			continue
		}
		jr.Scenarios = append(jr.Scenarios, struct {
			Name         string  `json:"name"`
			OutageSec    int     `json:"outage_sec"`
			Days         int     `json:"days"`
			Missed       int     `json:"missed"`
			Backfilled   int     `json:"backfilled"`
			Missing      int     `json:"missing"`
			Completeness float64 `json:"completeness"`
			PeakSec      int     `json:"peak_sec"`
			Saturated    int     `json:"saturated"`
		}{fmt.Sprintf("cap=%d", cap), 0, res.Days, res.Missed, res.Backfilled, res.Missing,
			res.Completeness, res.WorstPeakSec, res.WorstSaturated})
	}
	if len(demo.Rows) > 0 {
		row := demo.Rows[0]
		jr.Ledger.DayKey = row.DayKey
		jr.Ledger.Missed = row.Expected
		jr.Ledger.Backfilled = row.Backfilled
		jr.Ledger.Skipped = row.Skipped
		jr.Ledger.Shortfall = row.Shortfall
		jr.Ledger.Unexplained = row.Unexplained
	}
	b, err := json.MarshalIndent(jr, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
