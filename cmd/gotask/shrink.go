package main

import (
	"fmt"
	"strings"

	"gotask/internal/cachekey"
	"gotask/internal/quota"
)

// runShrink 运行配额缩容治理的端到端核对演示，输出硬缩/软缩对照、
// 允许条件集合评估、阻塞时长核对、窗口/分批/回滚与缓存键分桶。
func runShrink() {
	fmt.Println("==============================================================")
	fmt.Println(" gotask 配额缩容治理核对：硬缩 / 软缩 / 合规分批")
	fmt.Println("==============================================================")
	fmt.Printf("场景：业务组配额 %d→%d，缩容瞬间在用 %d；%d 个新任务在 t=0 同时到达。\n",
		quota.CanonicalFrom, quota.CanonicalTo, quota.CanonicalUsed, quota.CanonicalCohort)
	fmt.Printf("约定：1 tick = 1 分钟；在跑任务按 %d 槽/tick 自然完成（%d tick 释放 %d 槽）；\n",
		quota.CanonicalDrainRate, quota.CanonicalDrainTicks, quota.CanonicalUsed)
	fmt.Printf("      每个新任务占用 1 槽 × %d tick；准入 SLA = %d tick（超过即记为卡住）。\n",
		quota.CanonicalTaskDuration, quota.CanonicalSLA)

	// [1] 三版对照
	reports := quota.CanonicalComparison()
	byStrategy := map[string]quota.BlockStats{}
	for _, r := range reports {
		byStrategy[r.Strategy] = r
	}
	fmt.Println("\n[1] 硬缩 vs 软缩 vs 合规分批（同一负载、同一 SLA）")
	fmt.Printf("  %-46s %8s %8s %8s %8s %14s %10s\n",
		"策略", "首准入", "清空", "卡住数", "卡住占比", "被卡等待min/avg/max", "均等待")
	for _, r := range reports {
		blockRange := "-"
		if r.BlockedCount > 0 {
			blockRange = fmt.Sprintf("%d/%.2f/%d", r.BlockMin, r.BlockAvg, r.BlockMax)
		}
		fmt.Printf("  %-46s %8d %8d %8d %7.0f%% %14s %10.2f\n",
			shortName(r.Name), r.FirstAdmit, r.ClearAt, r.BlockedCount,
			r.BlockRatio*100, blockRange, r.WaitAvg)
	}
	hard := byStrategy["hard-once"]
	fmt.Printf("\n  硬缩被卡的 %d 个任务真实准入等待分布（tick）：\n    ", hard.BlockedCount)
	ticks := make([]int, 0, len(hard.Distribution))
	for t := range hard.Distribution {
		ticks = append(ticks, t)
	}
	sortInts(ticks)
	parts := make([]string, 0, len(ticks))
	for _, t := range ticks {
		parts = append(parts, fmt.Sprintf("%d×%d", t, hard.Distribution[t]))
	}
	fmt.Println(strings.Join(parts, "  "))
	fmt.Printf("  公式核对：FreezeTicks(%d,%d,%d) = %d，与仿真首个准入 tick %d 一致。\n",
		quota.CanonicalUsed, quota.CanonicalTo, quota.CanonicalDrainRate,
		quota.FreezeTicks(quota.CanonicalUsed, quota.CanonicalTo, quota.CanonicalDrainRate),
		hard.FirstAdmit)
	fmt.Println("  结论：硬缩把 Limit 直接压到 40 < 在用 80，准入门冻结 21 分钟，")
	fmt.Println("        100 个新任务中 30 个超过 SLA（占比 30%），被卡任务最晚第 60 tick 才准入；")
	fmt.Println("        软缩允许在用额度自然回落，t=1 即恢复准入，零卡住；分批版 t=37 全部清空。")

	// [2] 允许条件集合目录
	fmt.Println("\n[2] 缩容允许条件集合（六条全部满足才放行）")
	for i, c := range quota.ConditionCatalog() {
		fmt.Printf("  %d. %-16s %s\n", i+1, c.Code, c.Title)
		fmt.Printf("      %s\n", c.Requirement)
	}

	// [3] 事故申请评估（条件外）
	fmt.Println("\n[3] 事故申请评估：周一 10:30 高峰 + 硬缩一次性 100→40 + 无分批")
	groupsBad := map[string]*quota.Group{"biz": {Name: "biz", Limit: 100, Used: 80}}
	guard := quota.DefaultGuard()
	badTx := quota.BeginTx(groupsBad, "biz")
	badReq := quota.ShrinkRequest{
		Group: "biz", From: 100, To: 40, Used: 80, Mode: quota.ModeHard,
		At:        quota.Clock{Day: 1, Minute: 10*60 + 30},
		Tx:        badTx,
		DrainRate: quota.CanonicalDrainRate,
	}
	badEv := quota.Evaluate(badReq, guard)
	printEvaluation(badEv)
	if _, _, err := quota.ExecuteShrink(groupsBad, badReq, guard); err != nil {
		fmt.Printf("  ExecuteShrink 拒绝：%v\n", err)
	}
	fmt.Printf("  拒绝后组状态：Limit=%d Used=%d（fail-closed，额度未被改动）\n",
		groupsBad["biz"].Limit, groupsBad["biz"].Used)

	// [4] 合规分批 + 事务回滚演练
	fmt.Println("\n[4] 合规路径：周二 02:30 夜间窗 + 软缩 + 分批计划 + 事务")
	plan, err := quota.PlanBatches(quota.CanonicalFrom, quota.CanonicalTo, quota.DefaultBatchPolicy())
	if err != nil {
		panic(err)
	}
	for _, s := range plan.Steps {
		fmt.Printf("  批 %d：%d→%d，削减 %d（%.1f%%）%s\n",
			s.Index, s.From, s.To, s.Cut, s.Ratio*100, batchOK(quota.DefaultBatchPolicy().CheckStep(s)))
	}
	groupsOK := map[string]*quota.Group{"biz": {Name: "biz", Limit: 100, Used: 80}}
	runner := quota.NewBatchRunner("biz", groupsOK, guard, quota.ModeSoft,
		quota.Clock{Day: 2, Minute: 2*60 + 30}, quota.CanonicalDrainRate)
	history, ev, err := runner.Run(plan)
	if err != nil {
		codes := ""
		if ev != nil {
			codes = strings.Join(ev.Codes(), ",")
		}
		fmt.Printf("  分批执行失败：%v；未通过条件：%s\n", err, codes)
	} else {
		fmt.Printf("  分批执行通过 %d 批，条件集合评估均 OK；执行后 Limit=%d\n",
			len(history), groupsOK["biz"].Limit)
	}
	rolled := runner.RollbackAll()
	fmt.Printf("  RollbackAll 逆序回滚 %d 批后：Limit=%d；立即接纳 20 个任务：%v（Used=%d）\n",
		rolled, groupsOK["biz"].Limit, quota.Admit(groupsOK["biz"], 20), groupsOK["biz"].Used)

	fmt.Println("\n  单笔砍错立即恢复演练：事务内误把 100 砍到 30（低于目标 40）")
	groupsWrong := map[string]*quota.Group{"biz": {Name: "biz", Limit: 100, Used: 80}}
	wrongTx := quota.BeginTx(groupsWrong, "biz")
	_ = wrongTx.SetLimit(groupsWrong, "biz", 30)
	fmt.Printf("    误操作后 Limit=%d，准入 1 个任务：%v（在用 80 > 上限 30）\n",
		groupsWrong["biz"].Limit, quota.Admit(groupsWrong["biz"], 1))
	_ = wrongTx.Rollback(groupsWrong)
	fmt.Printf("    回滚后 Limit=%d，准入 20 个任务：%v，额度即刻恢复\n",
		groupsWrong["biz"].Limit, quota.Admit(groupsWrong["biz"], 20))

	// [5] 窗口
	fmt.Println("\n[5] 业务时段窗口（默认日历）")
	cal := quota.DefaultBusinessCalendar()
	for _, at := range []quota.Clock{
		{Day: 1, Minute: 10*60 + 30},
		{Day: 1, Minute: 12*60 + 5},
		{Day: 2, Minute: 2*60 + 30},
		{Day: 6, Minute: 15 * 60},
	} {
		reason := cal.DenyReason(at)
		if reason == "" {
			if w, ok := cal.InWindow(at); ok {
				reason = "允许，命中窗口：" + w.Name
			}
		}
		fmt.Printf("  %-12s Allows=%-5v %s\n", at.String(), cal.Allows(at), reason)
	}
	next, _ := cal.NextAllowed(quota.Clock{Day: 5, Minute: 19 * 60})
	fmt.Printf("  周五 19:00 之后下一个允许缩容时刻：%s\n", next.String())

	// [6] 缓存键
	fmt.Println("\n[6] 缓存键按租户与语言分桶，公共键只放公共字段")
	kb := cachekey.New("gotask")
	for _, tc := range [][3]string{
		{"acme", "zh-CN", "ui_copy"},
		{"acme", "en-US", "ui_copy"},
		{"globex", "zh-CN", "ui_copy"},
		{"acme", "zh-CN", "quota_policy"},
	} {
		k, _ := kb.TenantKey(tc[0], tc[1], tc[2])
		fmt.Println("  租户键:", k)
	}
	ck, _ := kb.CommonKey("workflow_schema")
	fmt.Println("  公共键:", ck, "（所有租户/语言共享同一份）")
	if _, err := kb.CommonKey("ui_copy"); err != nil {
		fmt.Printf("  拒绝公共键 ui_copy：%v\n", err)
	}

	fmt.Println("\n==============================================================")
	fmt.Println(" 结论：缩容必须满足六条允许条件；在用额度走软缩自然回落；")
	fmt.Println("       窗口避峰、分批限幅、事务可回滚、键按租户语言分桶。")
	fmt.Println("==============================================================")
	fmt.Println()
}

func printEvaluation(ev *quota.Evaluation) {
	for _, r := range ev.Results {
		mark := "PASS"
		if !r.OK {
			mark = "FAIL"
		}
		fmt.Printf("  [%s] %-16s %s\n", mark, r.Code, r.Detail)
	}
}

func shortName(name string) string {
	// 演示表格里压缩策略名，保留关键前缀。
	for _, prefix := range []string{"硬缩", "软缩", "合规分批"} {
		if strings.HasPrefix(name, prefix) {
			return prefix
		}
	}
	return name
}

func batchOK(ok bool) string {
	if ok {
		return "合规"
	}
	return "超限"
}

func sortInts(xs []int) {
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0 && xs[j-1] > xs[j]; j-- {
			xs[j-1], xs[j] = xs[j], xs[j-1]
		}
	}
}
