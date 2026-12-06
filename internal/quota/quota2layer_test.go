package quota

import (
	"strings"
	"testing"
)

// 1) 单层共享配额：无优先级 vs 组内优先级，实时等待恰差四倍，证明必须再切一层。
func TestFlatProofFourTimes(t *testing.T) {
	cfg := FlatProof()
	fifo, err := Run(cfg, FlatFIFO)
	if err != nil {
		t.Fatal(err)
	}
	prio, err := Run(cfg, FlatPrio)
	if err != nil {
		t.Fatal(err)
	}
	if fifo.Unadmitted != 0 || prio.Unadmitted != 0 {
		t.Fatalf("存在未准入任务：fifo=%d prio=%d", fifo.Unadmitted, prio.Unadmitted)
	}
	fifoRT, prioRT := fifo.PerClass[ClassRT], prio.PerClass[ClassRT]
	if fifoRT.WaitSum != 8 || prioRT.WaitSum != 2 {
		t.Fatalf("实时等待基线不符：FIFO=%d 优先级=%d", fifoRT.WaitSum, prioRT.WaitSum)
	}
	if ratio := fifoRT.WaitSum / prioRT.WaitSum; ratio != 4 {
		t.Fatalf("等待时长应差四倍，实为 %d 倍（%d vs %d）", ratio, fifoRT.WaitSum, prioRT.WaitSum)
	}
	if prio.PerClass[ClassBatch].DrainAt <= fifo.PerClass[ClassBatch].DrainAt {
		t.Fatal("优先级版靠推迟批量换取实时，批量排空不应早于 FIFO 版")
	}
}

// 2) 二层切分把实时等待从 8 直接压到 0：配额隔离才是根治，优先级只是缓解。
func TestTwoLayerBeatsFlat(t *testing.T) {
	cfg := FlatProof()
	fifo, _ := Run(cfg, FlatFIFO)
	split, err := Run(SplitConfig(cfg, 5, Split), Split)
	if err != nil {
		t.Fatal(err)
	}
	if split.PerClass[ClassRT].WaitSum != 0 {
		t.Fatalf("二层切分后实时不应排队，等待=%d", split.PerClass[ClassRT].WaitSum)
	}
	if split.PerClass[ClassRT].WaitSum >= fifo.PerClass[ClassRT].WaitSum {
		t.Fatal("二层切分相对单层 FIFO 无改善")
	}
	if split.Unadmitted != 0 {
		t.Fatalf("二层切分存在未准入任务 %d", split.Unadmitted)
	}
}

// 3) 切分可行区间：B∈[4,8]，两端各有一条 SLO 把守。
func TestSweepRange(t *testing.T) {
	fr := Sweep(SweepLoad(), DefaultSLO())
	if fr.BatchMin != 4 || fr.BatchMax != 8 {
		t.Fatalf("可行区间应为 [4,8]，实为 [%d,%d]", fr.BatchMin, fr.BatchMax)
	}
	byB := map[int]SweepPoint{}
	for _, p := range fr.Points {
		byB[p.BatchCap] = p
	}
	for _, b := range []int{4, 5, 6, 7, 8} {
		if !byB[b].OK {
			t.Fatalf("区间内 B=%d 应可行：%s", b, byB[b].Reason)
		}
	}
	if byB[3].OK || !strings.Contains(byB[3].Reason, "批量排空") {
		t.Fatalf("B=3 应因批量 SLO 出局：%+v", byB[3])
	}
	if byB[9].OK || !strings.Contains(byB[9].Reason, "实时等待") {
		t.Fatalf("B=9 应因实时 SLO 出局：%+v", byB[9])
	}
	if byB[0].OK || byB[10].OK {
		t.Fatal("零额度端点不可行")
	}
}

// 4) 区间两端核对：越过左界批量等待/排空各差 12 tick；越过右界实时等待翻倍。
func TestSweepEndpointsDelta(t *testing.T) {
	base := SweepLoad()
	run := func(b int) *Report {
		r, err := Run(SplitConfig(base, b, Split), Split)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	leftOut, leftIn := run(3), run(4)
	if d := leftOut.PerClass[ClassBatch].WaitMax - leftIn.PerClass[ClassBatch].WaitMax; d != 12 {
		t.Fatalf("左端批量最大等待差应为 12，实为 %d（%d vs %d）",
			d, leftOut.PerClass[ClassBatch].WaitMax, leftIn.PerClass[ClassBatch].WaitMax)
	}
	if d := leftOut.PerClass[ClassBatch].DrainAt - leftIn.PerClass[ClassBatch].DrainAt; d != 12 {
		t.Fatalf("左端批量排空差应为 12，实为 %d（%d vs %d）",
			d, leftOut.PerClass[ClassBatch].DrainAt, leftIn.PerClass[ClassBatch].DrainAt)
	}
	if leftIn.PerClass[ClassRT].WaitMax != 0 || leftOut.PerClass[ClassRT].WaitMax != 0 {
		t.Fatal("左界移动不应影响实时等待")
	}
	rightIn, rightOut := run(8), run(9)
	if rightIn.PerClass[ClassRT].WaitMax != 1 || rightOut.PerClass[ClassRT].WaitMax != 2 {
		t.Fatalf("右端实时最大等待应为 1->2（翻倍破 SLO），实为 %d->%d",
			rightIn.PerClass[ClassRT].WaitMax, rightOut.PerClass[ClassRT].WaitMax)
	}
	// 单槽下排队任务增多，累计等待 1->6，实时类整体劣化
	if rightIn.PerClass[ClassRT].WaitSum != 1 || rightOut.PerClass[ClassRT].WaitSum != 6 {
		t.Fatalf("右端实时累计等待应为 1->6，实为 %d->%d",
			rightIn.PerClass[ClassRT].WaitSum, rightOut.PerClass[ClassRT].WaitSum)
	}
	if rightIn.PerClass[ClassBatch].DrainAt != rightOut.PerClass[ClassBatch].DrainAt {
		t.Fatal("右界移动不应影响批量排空")
	}
}

// 5) 借调：批量空闲时实时突发占用其空闲槽，实时等待清零，且轨迹可追溯。
func TestBorrowIdleLend(t *testing.T) {
	base := BorrowLoad()
	split, err := Run(SplitConfig(base, 5, Split), Split)
	if err != nil {
		t.Fatal(err)
	}
	borrow, err := Run(SplitConfig(base, 5, SplitBorrow), SplitBorrow)
	if err != nil {
		t.Fatal(err)
	}
	if split.PerClass[ClassRT].WaitSum <= 0 {
		t.Fatal("对照场景实时本应排队")
	}
	if borrow.PerClass[ClassRT].WaitSum != 0 || borrow.PerClass[ClassRT].WaitMax != 0 {
		t.Fatalf("借调后实时等待应为 0，实为 sum=%d max=%d",
			borrow.PerClass[ClassRT].WaitSum, borrow.PerClass[ClassRT].WaitMax)
	}
	if n := strings.Count(borrow.Trace, "借调 1 槽 batch->rt"); n != 5 {
		t.Fatalf("应发生 5 次批量->实时借调，轨迹=%q", borrow.Trace)
	}
	if borrow.Unadmitted != 0 {
		t.Fatalf("借调场景存在未准入任务 %d", borrow.Unadmitted)
	}
}

// 6) 回收：批量恢复后实时让回额度，批量吞吐与不借调版一致，账本归零。
func TestRecallOnRecovery(t *testing.T) {
	base := BorrowLoad()
	split, err := Run(SplitConfig(base, 5, Split), Split)
	if err != nil {
		t.Fatal(err)
	}
	borrow, err := Run(SplitConfig(base, 5, SplitBorrow), SplitBorrow)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(borrow.Trace, "回收 5 槽 batch<-rt") {
		t.Fatalf("批量恢复后应回收 5 槽，轨迹=%q", borrow.Trace)
	}
	if borrow.PerClass[ClassBatch].DrainAt != split.PerClass[ClassBatch].DrainAt {
		t.Fatalf("回收后批量排空 %d 应与不借调版 %d 一致",
			borrow.PerClass[ClassBatch].DrainAt, split.PerClass[ClassBatch].DrainAt)
	}
	if borrow.PerClass[ClassBatch].WaitSum != split.PerClass[ClassBatch].WaitSum {
		t.Fatal("回收机制不应增加批量等待")
	}
	if !strings.Contains(borrow.Trace, "t=41 回收") {
		t.Fatalf("回收应在批量恢复的下一 tick 触发，轨迹=%q", borrow.Trace)
	}
}

// 7) 池单元：借调按空闲截断、准入优先固有槽、回收不抢在跑租约、账本最终归零。
func TestPoolLendRecallUnit(t *testing.T) {
	p, err := NewPool(10, map[string]int{ClassBatch: 6, ClassRT: 4})
	if err != nil {
		t.Fatal(err)
	}
	// 批量已有 4 个在跑，只能借出 2 个空闲槽
	for i := 0; i < 4; i++ {
		if _, ok := p.Admit(ClassBatch); !ok {
			t.Fatal("批量固有槽准入失败")
		}
	}
	if n := p.Lend(ClassBatch, ClassRT, 10); n != 2 {
		t.Fatalf("借调应被空闲截断为 2，实为 %d", n)
	}
	if p.Cap(ClassBatch) != 6 || p.Cap(ClassRT) != 4 {
		t.Fatal("借调不得改动固有额度")
	}
	// 实时先占满自身 4 个固有槽，资金来源必须为空
	var rtIDs []int
	for i := 0; i < 4; i++ {
		id, ok := p.Admit(ClassRT)
		if !ok {
			t.Fatal("实时固有槽准入失败")
		}
		if from, _ := p.LeaseFrom(id); from != "" {
			t.Fatal("固有槽未被优先使用")
		}
		rtIDs = append(rtIDs, id)
	}
	// 再开 2 个实时租约，必须落在借入槽上，来源可追溯
	for i := 0; i < 2; i++ {
		id, ok := p.Admit(ClassRT)
		if !ok {
			t.Fatal("借入槽准入失败")
		}
		from, _ := p.LeaseFrom(id)
		if from != ClassBatch {
			t.Fatalf("借入租约来源应为 batch，实为 %q", from)
		}
		rtIDs = append(rtIDs, id)
	}
	if p.Active() != 10 {
		t.Fatalf("全组应跑满 10，实为 %d", p.Active())
	}
	if err := p.Check(); err != nil {
		t.Fatalf("满负载不变量破裂: %v", err)
	}
	// 两个借入租约在跑时，回收量必须为 0，不能强抢
	if n := p.Recall(ClassBatch, ClassRT, 2); n != 0 {
		t.Fatalf("在跑租约占用时应回收 0，实为 %d", n)
	}
	p.Release(rtIDs[4])
	if n := p.Recall(ClassBatch, ClassRT, 2); n != 1 {
		t.Fatalf("释放一个借入租约后应回收 1，实为 %d", n)
	}
	p.Release(rtIDs[5])
	if n := p.Recall(ClassBatch, ClassRT, 2); n != 1 {
		t.Fatalf("再释放后应回收剩余 1，实为 %d", n)
	}
	if p.Lent(ClassBatch) != 0 || p.Borrowed(ClassRT) != 0 {
		t.Fatal("全部回收后借调账本应归零")
	}
	if err := p.Check(); err != nil {
		t.Fatalf("回收后不变量破裂: %v", err)
	}
}

// 8) 构造与不变量守卫。
func TestPoolValidation(t *testing.T) {
	if _, err := NewPool(10, map[string]int{ClassBatch: 6}); err == nil {
		t.Fatal("额度之和不等于总量应拒绝")
	}
	if _, err := NewPool(10, map[string]int{ClassBatch: 0, ClassRT: 10}); err == nil {
		t.Fatal("零额度类应拒绝")
	}
	p, err := NewPool(10, map[string]int{ClassBatch: 5, ClassRT: 5})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, ok := p.Admit(ClassBatch); !ok {
			t.Fatal("固有槽准入失败")
		}
	}
	if _, ok := p.Admit(ClassBatch); ok {
		t.Fatal("无借入时超卖应被拒绝")
	}
	if err := p.Check(); err != nil {
		t.Fatalf("正常状态不变量破裂: %v", err)
	}
	if n := p.Lend(ClassBatch, ClassRT, 1); n != 0 {
		t.Fatalf("批量无空闲槽时借调应为 0，实为 %d", n)
	}
}
