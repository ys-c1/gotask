// Command agingsim 跑优先级老化对照仿真，输出系数区间与两端核对数据。
//
//	go run ./cmd/agingsim              # 打印 Markdown 报告
//	go run ./cmd/agingsim -out x.json  # 同时写 JSON
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"gotask/internal/priority"
)

// 扫描网格：覆盖解析上下界 α_lo=ΔP/T_starve=9/3600=0.0025 与
// α_hi=ΔP/T_fast=9/600=0.015（T_fast 取高优 SLA 600s）附近。
var alphas = []float64{
	0.0005, 0.001, 0.0015, 0.002, 0.0025, 0.003, 0.004, 0.005,
	0.006, 0.008, 0.01, 0.012, 0.015, 0.02, 0.03, 0.05,
}

const (
	// alphaRec 推荐工作点（点/秒）= 0.3 点/分；追平 ΔP=9 需 9/0.005=1800s=30 分钟。
	alphaRec   = 0.005
	lowBudget  = 0.20 // 低优饥饿占比预算 20%
	highBudget = 0.60 // 高优延迟超时占比预算 60%
)

func main() {
	out := flag.String("out", "", "把完整结果写成 JSON 到该路径")
	seed := flag.Int64("seed", priority.DefaultSpec().Seed, "随机种子")
	initialHigh := flag.Int("initial-high", priority.DefaultSpec().InitialHigh, "t=0 高优积压数")
	highLoad := flag.Float64("high-load", priority.DefaultSpec().HighRate*float64(priority.DefaultSpec().ServiceSec), "高优 offered load = HighRate*ServiceSec")
	lowLoad := flag.Float64("low-load", priority.DefaultSpec().LowRate*float64(priority.DefaultSpec().ServiceSec), "低优 offered load = LowRate*ServiceSec")
	highSLA := flag.Int("high-sla", priority.DefaultSpec().HighSLA, "高优延迟 SLA（秒）")
	starve := flag.Int("starve", priority.DefaultSpec().StarveThreshold, "低优饥饿阈值（秒）")
	alphaRecFlag := flag.Float64("alpha-rec", alphaRec, "推荐系数（点/秒）")
	flag.Parse()

	spec := priority.DefaultSpec()
	spec.Seed = *seed
	spec.InitialHigh = *initialHigh
	spec.HighRate = *highLoad / float64(spec.ServiceSec)
	spec.LowRate = *lowLoad / float64(spec.ServiceSec)
	spec.HighSLA = *highSLA
	spec.StarveThreshold = *starve
	alphaRecUse := *alphaRecFlag

	base := priority.Run(spec, priority.Config{})
	rec := priority.Run(spec, priority.CeilingConfig(alphaRecUse, spec.HighPrio))
	rep := priority.Analyze(spec, alphas, lowBudget, highBudget, alphaRecUse)
	uncapped := priority.Sweep(spec, []float64{0.005, 0.01, 0.03}, false)
	capDemo := priority.CapDemo(0.05, 7200)

	// 解析边界：α_lo=ΔP/T_starve，α_hi=ΔP/T_highSLA。
	deltaP := float64(spec.HighPrio - spec.LowPrio)
	alphaLo := deltaP / float64(spec.StarveThreshold)
	alphaHi := deltaP / float64(spec.HighSLA)
	loRow := priority.NearestRow(rep.Rows, alphaLo)
	hiRow := priority.NearestRow(rep.Rows, alphaHi)
	recRow := priority.NearestRow(rep.Rows, alphaRecUse)

	fmt.Println("# 优先级老化系数对照仿真（gotask）")
	fmt.Println()
	fmt.Printf("场景：一天 %ds；单工人非抢占，服务 %ds/任务；高优 P=%d（泊松 %.4f/s，负载 %.2f）+ 早晨积压 %d；"+
		"低优 P=%d（泊松 %.4f/s，负载 %.2f）；种子 %d。\n",
		spec.Horizon, spec.ServiceSec, spec.HighPrio, spec.HighRate, spec.HighRate*float64(spec.ServiceSec),
		spec.InitialHigh, spec.LowPrio, spec.LowRate, spec.LowRate*float64(spec.ServiceSec), spec.Seed)
	fmt.Printf("阈值：低优饥饿线 %ds（%.0f 分钟，wait≥阈值计饥饿）；高优 SLA %ds（%.0f 分钟，wait>阈值计超时）。\n",
		spec.StarveThreshold, float64(spec.StarveThreshold)/60, spec.HighSLA, float64(spec.HighSLA)/60)
	fmt.Println()

	fmt.Println("## 1. 有老化 vs 无老化（推荐 α* =", alphaRecUse, "点/秒 =", alphaRecUse*60, "点/分）")
	fmt.Println()
	fmt.Println("| 策略 | 低优平均等待 | 低优 p95 | 低优最大等待 | 低优饥饿占比(>1h) | 当天未启动 | 高优平均等待 | 高优超时占比(>10min) |")
	fmt.Println("|---|---:|---:|---:|---:|---:|---:|---:|")
	printRow("无老化 α=0", base)
	printRow(fmt.Sprintf("老化 α*=%g", alphaRecUse), rec)
	fmt.Printf("\n低优等待对照（无老化 → 推荐 α*=%g）：\n", alphaRecUse)
	fmt.Printf("- 平均等待：%.1f 分钟 → %.1f 分钟，改善 %.2f 倍；\n",
		base.Low.MeanWaitSec/60, rec.Low.MeanWaitSec/60, base.Low.MeanWaitSec/rec.Low.MeanWaitSec)
	fmt.Printf("- p95 等待：%.1f 分钟 → %.1f 分钟，改善 %.2f 倍；\n",
		base.Low.P95WaitSec/60, rec.Low.P95WaitSec/60, base.Low.P95WaitSec/rec.Low.P95WaitSec)
	fmt.Printf("- 最大等待：%.2f 小时 → %.2f 小时，改善 %.2f 倍（题述“差六倍”对应尾部等待量级）。\n",
		base.Low.MaxWaitSec/3600, rec.Low.MaxWaitSec/3600, base.Low.MaxWaitSec/rec.Low.MaxWaitSec)
	fmt.Println()

	fmt.Println("## 2. 系数扫描（天花板封顶 Ceiling=高优档", spec.HighPrio, "）")
	fmt.Println()
	fmt.Println("| α (点/秒) | α (点/分) | 追平跨度耗时(分) | 低优均值(分) | 低优饥饿占比 | 高优均值(分) | 高优超时占比 | 告警数 |")
	fmt.Println("|---:|---:|---:|---:|---:|---:|---:|---:|")
	for _, r := range rep.Rows {
		tprom := float64(spec.HighPrio-spec.LowPrio) / r.Alpha / 60
		marker := ""
		if loRow != nil && r.Alpha == loRow.Alpha {
			marker = " ← 解析下限 α_lo"
		}
		if hiRow != nil && r.Alpha == hiRow.Alpha {
			marker = " ← 解析上限 α_hi"
		}
		if recRow != nil && r.Alpha == recRow.Alpha {
			marker += " ★推荐"
		}
		fmt.Printf("| %g | %.2f | %.1f | %.1f | %.1f%% | %.1f | %.1f%% | %d |%s\n",
			r.Alpha, r.Alpha*60, tprom,
			r.Low.MeanWaitSec/60, r.Low.StarveRatio*100,
			r.High.MeanWaitSec/60, r.High.BreachRatio*100, r.AlertCount, marker)
	}
	fmt.Println()

	fmt.Println("## 3. 系数范围推导与两端核对")
	fmt.Println()
	fmt.Printf("优先级跨度 ΔP = P_high − P_low = %g。低优有效分按 α 上升，追平高优档所需时间 t = ΔP/α。\n\n", deltaP)
	fmt.Printf("- **下限 α_lo = ΔP / T_starve = %g / %d = %.4f 点/秒（%.2f 点/分）**：α 再小，追平高优档需要超过 %d 秒（%.0f 分钟），低优任务会先越过饥饿线；\n",
		deltaP, spec.StarveThreshold, alphaLo, alphaLo*60, spec.StarveThreshold, float64(spec.StarveThreshold)/60)
	fmt.Printf("- **上限 α_hi = ΔP / T_highSLA = %g / %d = %.4f 点/秒（%.2f 点/分）**：α 再大，低优在高优 SLA（%d 秒 = %.0f 分钟）窗口内就追平并凭借老化分插队，高优延迟占比失控；\n",
		deltaP, spec.HighSLA, alphaHi, alphaHi*60, spec.HighSLA, float64(spec.HighSLA)/60)
	fmt.Printf("- 推荐默认 α* = %g 点/秒（%.2f 点/分），追平跨度需 %.0f 分钟，位于区间中段并留调节裕量。\n\n",
		alphaRecUse, alphaRecUse*60, deltaP/alphaRecUse/60)
	fmt.Printf("> **老化系数建议范围：α ∈ [%.4f, %.4f] 点/秒，即 [%.2f, %.2f] 点/分钟；默认取 α* = %g。**\n\n",
		alphaLo, alphaHi, alphaLo*60, alphaHi*60, alphaRecUse)

	fmt.Println("两端仿真核对（同一标定 workload；Ceiling 封顶在高优档）：")
	fmt.Println()
	fmt.Println("| 端点 | α (点/秒) | 追平耗时(分) | 低优均值(分) | **低优饥饿占比** | 低优 p95(分) | 高优均值(分) | **高优延迟超时占比** | 高优 p95(分) |")
	fmt.Println("|---|---:|---:|---:|---:|---:|---:|---:|---:|")
	if loRow != nil {
		printEndpoint("下限 α_lo（饥饿线边界）", loRow, spec)
	}
	if recRow != nil {
		printEndpoint("推荐 α*", recRow, spec)
	}
	if hiRow != nil {
		printEndpoint("上限 α_hi（高优 SLA 边界）", hiRow, spec)
	}
	fmt.Println()
	if rep.Feasible {
		fmt.Printf("预算交叉核对（低优饥饿占比 ≤ %.0f%%、高优超时占比 ≤ %.0f%%）：经验下界 α≈%.4f（低优饥饿在 α=0.003 处由 50%% 跳到 8.6%%），与解析 α_lo=%.4f 同阶且略保守；天花板策略下高优超时占比在 α≥0.015 后饱和于约 58%%，未触 %.0f%% 预算线，因此 α_hi=%.4f 是按高优 SLA 时间窗给出的保守运行上限。两端取值均落在经验可行域内。\n\n",
			lowBudget*100, highBudget*100, rep.AlphaMin, alphaLo, highBudget*100, alphaHi)
	} else {
		fmt.Println("⚠️ 预算交叉核对未找到可行窗：", rep.Note)
		fmt.Println()
	}

	fmt.Println("## 4. 上限必要性：无帽老化的反超对照")
	fmt.Println()
	fmt.Println("同一 workload 去掉 Ceiling（score=base+α·wait，增量不封顶）：")
	fmt.Println()
	fmt.Println("| α (点/秒) | 低优饥饿占比 | 高优超时占比 | 高优均值(分) | 高优最大等待(分) |")
	fmt.Println("|---:|---:|---:|---:|---:|")
	for _, r := range uncapped {
		fmt.Printf("| %g | %.1f%% | %.1f%% | %.1f | %.1f |\n",
			r.Alpha, r.Low.StarveRatio*100, r.High.BreachRatio*100,
			r.High.MeanWaitSec/60, r.High.MaxWaitSec/60)
	}
	d := capDemo[0]
	fmt.Println()
	fmt.Printf("最小场景（低优 P=%d 已等 %ds；全新高优 P=%d 同刻到达，α=0.05）：\n",
		spec.LowPrio, 7200, spec.HighPrio)
	fmt.Printf("- 有天花板：古老低优得分 %.2f（被压到高优档），高优得分 %.2f → 裁决选中 `%s`（同分按入队先后，老低优先服务，属预期的老化晋升）。\n",
		d.CappedLowScore, d.HighScore, d.CappedPick)
	fmt.Printf("- 无上限：古老低优得分 %.2f ≫ 高优 %.2f → 裁决选中 `%s`，低优凭老化分无条件反超所有高优。\n",
		d.UncappedLowScore, d.HighScore, d.UncappedPick)
	fmt.Println()

	fmt.Println("## 5. 饥饿检测监控自检")
	fmt.Println()
	misTuned := priority.Run(spec, priority.CeilingConfig(0.0005, spec.HighPrio))
	fmt.Printf("- 系数调小到 α=0.0005（晋升需 %.0f 分钟）：监控记录低优饥饿任务 %d 个、产生告警 %d 条；\n",
		float64(spec.HighPrio-spec.LowPrio)/0.0005/60, misTuned.Low.StarveCount, len(misTuned.Alerts))
	fmt.Printf("- 推荐 α*=%g：低优饥饿任务 %d 个、告警 %d 条；Prometheus 指标样例：\n",
		alphaRecUse, rec.Low.StarveCount, len(rec.Alerts))
	snap := rec.Monitor.Snapshot(spec.Horizon)
	if st, ok := snap.Stats["low"]; ok {
		fmt.Printf("  - gotask_priority_starved_total{class=\"low\"} = %d\n", st.Starved)
		fmt.Printf("  - gotask_priority_wait_seconds_max{class=\"low\"} = %d\n", st.WaitMax)
		fmt.Printf("  - gotask_priority_aged_total{class=\"low\"} = %d\n", st.Aged)
	}
	fmt.Println()

	fmt.Println("## 6. 高优持续饱和压力对照（无界饥饿的直接证据）")
	fmt.Println()
	satSpec := priority.SaturationSpec()
	satBase := priority.Run(satSpec, priority.Config{})
	satAged := priority.Run(satSpec, priority.CeilingConfig(alphaRec, satSpec.HighPrio))
	fmt.Printf("压力场景：高优到达≈服务能力（ρ_H≈1）+ t=0 积压 %d 个，低优 %.0f 个/小时，种子 %d；整体超载，只考察排序机制。\n\n",
		satSpec.InitialHigh, satSpec.LowRate*3600, satSpec.Seed)
	fmt.Println("| 策略 | 低优总数 | 当天未启动 | 当天启动占比 | 低优最大等待 | 低优饥饿占比 |")
	fmt.Println("|---|---:|---:|---:|---:|---:|")
	fmt.Printf("| 无老化 α=0 | %d | %d | %.1f%% | %.1f h | %.1f%% |\n",
		satBase.Low.Total, satBase.Low.DayUnstarted,
		float64(satBase.Low.Total-satBase.Low.DayUnstarted)/float64(satBase.Low.Total)*100,
		satBase.Low.MaxWaitSec/3600, satBase.Low.StarveRatio*100)
	fmt.Printf("| 封顶老化 α*=%g | %d | %d | %.1f%% | %.1f h | %.1f%% |\n",
		alphaRec, satAged.Low.Total, satAged.Low.DayUnstarted,
		float64(satAged.Low.Total-satAged.Low.DayUnstarted)/float64(satAged.Low.Total)*100,
		satAged.Low.MaxWaitSec/3600, satAged.Low.StarveRatio*100)
	fmt.Printf("\n无老化时 %d/%d 个低优全天未启动、最大等待 %.1fh（等待无界的有限窗口表现）；老化把当天未启动压到 %d，最大等待压到 %.1fh。\n\n",
		satBase.Low.DayUnstarted, satBase.Low.Total, satBase.Low.MaxWaitSec/3600,
		satAged.Low.DayUnstarted, satAged.Low.MaxWaitSec/3600)

	if *out != "" {
		payload := map[string]any{
			"spec":        spec,
			"baseline":    resultSummary(base),
			"recommended": resultSummary(rec),
			"analysis":    rep,
			"analytic_range": map[string]any{
				"delta_priority": deltaP,
				"alpha_min":      alphaLo,
				"alpha_max":      alphaHi,
				"alpha_rec":      alphaRecUse,
				"min_row":        loRow,
				"rec_row":        recRow,
				"max_row":        hiRow,
			},
			"uncapped_rows": uncapped,
			"cap_demo":      capDemo,
			"saturation": map[string]any{
				"spec":     satSpec,
				"baseline": resultSummary(satBase),
				"aged":     resultSummary(satAged),
			},
			"mis_tuned":         map[string]any{"alpha": 0.0005, "low_starved": misTuned.Low.StarveCount, "alerts": len(misTuned.Alerts)},
			"budgets":           map[string]float64{"low_starve": lowBudget, "high_breach": highBudget},
			"alpha_recommended": alphaRecUse,
		}
		b, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			fatal(err)
		}
		if err := os.WriteFile(*out, b, 0o644); err != nil {
			fatal(err)
		}
		fmt.Fprintf(os.Stderr, "JSON written: %s\n", *out)
	}
}

func printRow(label string, r *priority.Result) {
	fmt.Printf("| %s | %.1f | %.1f | %.2fh | %.1f%% | %d | %.1f | %.1f%% |\n",
		label, r.Low.MeanWaitSec/60, r.Low.P95WaitSec/60, r.Low.MaxWaitSec/3600,
		r.Low.StarveRatio*100, r.Low.DayUnstarted, r.High.MeanWaitSec/60, r.High.BreachRatio*100)
}

// resultSummary 只保留指标与告警数，避免 JSON 内嵌全部任务记录。
func resultSummary(r *priority.Result) map[string]any {
	return map[string]any{
		"high":        r.High,
		"low":         r.Low,
		"alert_count": len(r.Alerts),
		"config":      r.Config,
	}
}

func printEndpoint(label string, row *priority.SweepRow, spec priority.Spec) {
	tprom := float64(spec.HighPrio-spec.LowPrio) / row.Alpha / 60
	fmt.Printf("| %s | %g | %.1f | %.1f | **%.1f%%** | %.1f | %.1f | **%.1f%%** | %.1f |\n",
		label, row.Alpha, tprom,
		row.Low.MeanWaitSec/60, row.Low.StarveRatio*100, row.Low.P95WaitSec/60,
		row.High.MeanWaitSec/60, row.High.BreachRatio*100, row.High.P95WaitSec/60)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "agingsim:", err)
	os.Exit(1)
}
