// policyreport 打印主流程与子流程各档的误放行率、阻塞时长及相对两个
// 全局极端基线（一律通过 / 一律拒绝）的差值，供监管评审与口径调整核对。
package main

import (
	"fmt"

	"gotask/internal/approval"
	"gotask/internal/sim"
)

func printTable(title string, policy approval.Policy, calib map[string]sim.Calib) {
	res, err := sim.Run(sim.Config{
		N: 500000, Seed: 20261208, TimeoutSec: 3600,
		EscalateSec: 7200, EscalateMiss: 0.02,
		Calib: calib, Policy: policy,
	})
	if err != nil {
		panic(err)
	}
	fmt.Println("==== " + title + " ====")
	fmt.Printf("锚点: 全局通过误放行=%.2f%% (目标12%%)  全局拒绝阻塞=%.0fs=%.2fx (目标4x)\n",
		res.GlobalPassFalseRate*100, res.GlobalRejBlock, res.GlobalRejBlock/res.GlobalPassBlock)
	fmt.Printf("分档整体: 误放行=%.2f%%  平均阻塞=%.0fs (%.2fx通过 / %.2fx拒绝)\n\n",
		res.TieredFalseRate*100, res.TieredBlock, res.TieredBlock/res.GlobalPassBlock,
		res.TieredBlock/res.GlobalRejBlock)
	fmt.Printf("%-3s %-13s %7s %9s %9s | %10s %10s %10s | %12s %14s %14s\n",
		"档", "默认动作", "超时笔", "档内误放", "全局误放", "分档阻塞", "通过阻塞", "拒绝阻塞",
		"误放行差值", "阻塞Δ对通过", "阻塞Δ对拒绝")
	for _, s := range res.Tiers {
		fmt.Printf("%-3s %-13s %7d %8.2f%% %8.2f%% | %10.0f %10.0f %10.0f | %+11.2f%% %+14.0f %+14.0f\n",
			s.Tier, s.Action, s.Expired, s.FalsePassRate*100, s.GlobalPassFPR*100,
			s.BlockSec, s.GlobalPassBlock, s.GlobalRejBlock,
			s.DeltaFalsePassVsPass*100, s.DeltaBlockVsPass, s.DeltaBlockVsReject)
	}
	fmt.Println()
}

func main() {
	printTable("主流程", approval.DefaultMainPolicy(), sim.MainCalib())
	sub, err := approval.FromConfig(approval.DefaultSubflowConfig())
	if err != nil {
		panic(err)
	}
	printTable("子流程(独立定档)", sub, sim.SubflowCalib())
}
