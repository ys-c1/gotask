package quota

import "testing"

func TestCanonicalComparisonReproducesThreeTenths(t *testing.T) {
	reports := CanonicalComparison()
	if len(reports) != 3 {
		t.Fatalf("应有三版对照，实际 %d", len(reports))
	}
	byStrategy := map[string]BlockStats{}
	for _, r := range reports {
		byStrategy[r.Strategy] = r
	}

	hard, ok := byStrategy["hard-once"]
	if !ok {
		t.Fatal("缺少硬缩版本")
	}
	// 事故复现：100 个新任务中恰好 30 个超过 50 tick 准入 SLA，占比三成。
	if hard.BlockedCount != 30 {
		t.Fatalf("硬缩被卡任务数=%d， want 30", hard.BlockedCount)
	}
	if hard.BlockRatio != 0.30 {
		t.Fatalf("硬缩被卡占比=%.2f， want 0.30", hard.BlockRatio)
	}
	if hard.FirstAdmit != 21 {
		t.Fatalf("硬缩首个任务准入 tick=%d， want 21（准入冻结 21 tick）", hard.FirstAdmit)
	}
	if hard.ClearAt != 60 {
		t.Fatalf("硬缩队列清空 tick=%d， want 60", hard.ClearAt)
	}
	if hard.BlockMin != 51 || hard.BlockMax != 60 {
		t.Fatalf("被卡任务真实等待区间=%d..%d， want 51..60", hard.BlockMin, hard.BlockMax)
	}
	wantDist := map[int]int{51: 4, 52: 4, 53: 4, 54: 4, 55: 4, 56: 2, 57: 2, 58: 2, 59: 2, 60: 2}
	if len(hard.Distribution) != len(wantDist) {
		t.Fatalf("等待分布键数=%d， want %d：%+v", len(hard.Distribution), len(wantDist), hard.Distribution)
	}
	for tick, n := range wantDist {
		if hard.Distribution[tick] != n {
			t.Fatalf("等待 %d 的任务数=%d， want %d（分布 %+v）", tick, hard.Distribution[tick], n, hard.Distribution)
		}
	}
	if hard.BlockAvg < 54.66 || hard.BlockAvg > 54.67 {
		t.Fatalf("被卡任务平均等待=%.2f， want ≈54.67", hard.BlockAvg)
	}

	soft, ok := byStrategy["soft-drain"]
	if !ok {
		t.Fatal("缺少软缩版本")
	}
	if soft.BlockedCount != 0 || soft.BlockRatio != 0 {
		t.Fatalf("软缩应零卡住，实际 blocked=%d ratio=%.2f", soft.BlockedCount, soft.BlockRatio)
	}
	if soft.FirstAdmit != 1 || soft.ClearAt != 50 {
		t.Fatalf("软缩 first=%d clear=%d， want 1/50", soft.FirstAdmit, soft.ClearAt)
	}

	batch, ok := byStrategy["batched"]
	if !ok {
		t.Fatal("缺少分批版本")
	}
	if batch.BlockedCount != 0 {
		t.Fatalf("合规分批应零卡住，实际 %d", batch.BlockedCount)
	}
	if batch.FirstAdmit != 1 || batch.ClearAt != 37 {
		t.Fatalf("分批 first=%d clear=%d， want 1/37", batch.FirstAdmit, batch.ClearAt)
	}
	if batch.WaitAvg >= soft.WaitAvg {
		t.Fatalf("分批平均等待 %.2f 应优于软缩 %.2f", batch.WaitAvg, soft.WaitAvg)
	}
}

func TestFreezeFormulaMatchesSimulationFirstAdmit(t *testing.T) {
	w := CanonicalWorkload()
	sim := Simulate(w, HardCap(CanonicalTo))
	formula := FreezeTicks(CanonicalUsed, CanonicalTo, CanonicalDrainRate)
	if sim.FirstAdmitAt != formula {
		t.Fatalf("仿真首个准入 %d 与冻结公式 %d 不一致", sim.FirstAdmitAt, formula)
	}
}

func TestSoftDrainCapTrajectory(t *testing.T) {
	cap := SoftDrainCap(80, 40, 40)
	// t=0 上限等于在用 80，无空闲；t=1 向上取整为 79；t=40 收敛到 40。
	if got := cap(0); got != 80 {
		t.Fatalf("soft cap(0)=%d want 80", got)
	}
	if got := cap(1); got != 79 {
		t.Fatalf("soft cap(1)=%d want 79", got)
	}
	if got := cap(39); got != 41 {
		t.Fatalf("soft cap(39)=%d want 41", got)
	}
	if got := cap(40); got != 40 {
		t.Fatalf("soft cap(40)=%d want 40", got)
	}
	if got := cap(99); got != 40 {
		t.Fatalf("soft cap(99)=%d want 40", got)
	}
	steps := StepCap([]CapStep{{At: 0, Cap: 80}, {At: 20, Cap: 60}, {At: 40, Cap: 40}})
	if steps(19) != 80 || steps(20) != 60 || steps(39) != 60 || steps(40) != 40 {
		t.Fatal("StepCap 台阶切换错误")
	}
}

func TestSimulatorFIFOAndCompletion(t *testing.T) {
	// 两个旧槽位在 t=1 释放；两个新任务 t=0 到达，各占 2 tick；上限恒为 1。
	w := Workload{
		StartUsed: 2,
		Releases:  []int{0, 2},
		Tasks: []SimTask{
			{ID: 0, Arrive: 0, Duration: 2},
			{ID: 1, Arrive: 0, Duration: 2},
		},
		Horizon: 10,
	}
	r := Simulate(w, HardCap(1))
	if r.FirstAdmitAt != 1 {
		t.Fatalf("t=1 释放 2 个旧槽后应放行首个任务，实际 first=%d", r.FirstAdmitAt)
	}
	// t=1 准入任务0（Used 回到 1）；任务0 在 t=3 初完成释放，任务1 于 t=3 准入。
	byID := map[int]TaskResult{}
	for _, tr := range r.Tasks {
		byID[tr.ID] = tr
	}
	if byID[0].AdmitAt != 1 || byID[1].AdmitAt != 3 {
		t.Fatalf("FIFO/到期释放时序错误：%+v %+v", byID[0], byID[1])
	}
	if r.ClearAt != 3 {
		t.Fatalf("ClearAt=%d want 3", r.ClearAt)
	}
}

func TestSimulatorUnadmittedCensored(t *testing.T) {
	w := Workload{
		StartUsed: 5,
		Releases:  nil,
		Tasks:     []SimTask{{ID: 0, Arrive: 0, Duration: 10}},
		Horizon:   3,
	}
	r := Simulate(w, HardCap(1))
	if r.Tasks[0].Admitted || r.Tasks[0].AdmitAt != -1 {
		t.Fatal("超限且无释放时任务不应准入")
	}
	if r.Tasks[0].Wait != 3 {
		t.Fatalf("未准入等待应截尾为 Horizon=3，实际 %d", r.Tasks[0].Wait)
	}
	if r.ClearAt != -1 {
		t.Fatal("存在未准入任务时 ClearAt 应为 -1")
	}
}
