package heartbeat

import (
	"errors"
	"testing"

	"gotask/internal/model"
)

func canonicalCfg() Config { return DefaultConfig() }

func TestBoundsCanonicalRange(t *testing.T) {
	c := canonicalCfg()
	min, max, err := c.Bounds()
	if err != nil {
		t.Fatalf("Canonical 区间应非空: %v", err)
	}
	if min != 11 || max != 15 {
		t.Fatalf("可行区间应为 [11,15]，实为 [%d,%d]", min, max)
	}
	rec, err := c.Recommend()
	if err != nil || rec != 13 {
		t.Fatalf("推荐值应为 13，实为 %d err=%v", rec, err)
	}
	for _, h := range []int{11, 12, 13, 14, 15} {
		if !c.InRange(h) {
			t.Fatalf("h=%d 应在区间内", h)
		}
	}
	for _, h := range []int{10, 16} {
		if c.InRange(h) {
			t.Fatalf("h=%d 不应在区间内", h)
		}
	}
}

func TestBoundsEmptyWhenSLATooTight(t *testing.T) {
	c := DefaultConfig()
	c.DetectSLA = 20 // K=3 -> max=6 < Smax+1=11
	if _, _, err := c.Bounds(); !errors.Is(err, ErrEmptyRange) {
		t.Fatalf("应报区间为空，实为 %v", err)
	}
	bad := Config{Interval: 0}
	if err := bad.Validate(); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("非法配置应包装 ErrBadOption，实为 %v", err)
	}
}

func TestHeartbeatMustCarryTaskAndEpochFencesOldExecutor(t *testing.T) {
	tr, err := NewTracker(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Assign("task-1", "exec-a", 0); err != nil {
		t.Fatal(err)
	}
	// 正常心跳（带任务编号 + 当前纪元）。
	if err := tr.Beat(Beat{TaskID: "task-1", Executor: "exec-a", Epoch: 1, At: 5}); err != nil {
		t.Fatalf("当前持有者心跳应接受: %v", err)
	}
	// 缺少任务编号。
	if err := tr.Beat(Beat{TaskID: "", Executor: "exec-a", Epoch: 1, At: 6}); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("缺任务编号应报参数错误，实为 %v", err)
	}
	// 未知任务编号。
	if err := tr.Beat(Beat{TaskID: "ghost", Executor: "exec-a", Epoch: 1, At: 6}); !errors.Is(err, ErrUnknownTask) {
		t.Fatalf("未知任务应报 ErrUnknownTask，实为 %v", err)
	}
	// 执行者变更：重派给 exec-b，纪元 1 -> 2。
	l, err := tr.Reassign("task-1", "exec-b", 10)
	if err != nil || l.Epoch != 2 {
		t.Fatalf("重派后纪元应为 2: %+v err=%v", l, err)
	}
	// 旧执行者 exec-a 的旧纪元心跳必须失效。
	err = tr.Beat(Beat{TaskID: "task-1", Executor: "exec-a", Epoch: 1, At: 12})
	if !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("旧纪元心跳应被 fencing 拒绝 ErrStaleEpoch，实为 %v", err)
	}
	// 同纪元但执行者不匹配同样拒绝。
	if err := tr.Beat(Beat{TaskID: "task-1", Executor: "exec-a", Epoch: 2, At: 12}); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("执行者不匹配应拒绝，实为 %v", err)
	}
	// 新执行者新纪元心跳接受。
	if err := tr.Beat(Beat{TaskID: "task-1", Executor: "exec-b", Epoch: 2, At: 12}); err != nil {
		t.Fatalf("新持有者心跳应接受: %v", err)
	}
	if got := tr.Counts().StaleRejects; got != 2 {
		t.Fatalf("陈旧心跳拒绝应为 2 次，实为 %d", got)
	}
}

// smallCfg 构造 h=10、租约 2h、宽限 1h 的小时钟配置，截止点 20/30 便于手算。
func smallCfg() Config {
	return Config{Interval: 10, MaxStep: 10, DetectSLA: 100, LeaseIntervals: 2, GraceIntervals: 1}
}

func TestOneRenewalChanceBeforeEviction(t *testing.T) {
	tr, err := NewTracker(smallCfg())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Assign("task-1", "exec-a", 0); err != nil {
		t.Fatal(err)
	}
	tr.ReportConn("exec-a", true, 0)

	if evs := tr.Tick(19); len(evs) != 0 {
		t.Fatalf("租约期内不应有事件，实为 %v", evs)
	}
	evs := tr.Tick(20)
	if len(evs) != 1 || evs[0].Type != EvSuspect {
		t.Fatalf("t=20 应进入续期宽限(suspect)，实为 %v", evs)
	}
	if l, _ := tr.Lease("task-1"); l.State != StateSuspect {
		t.Fatalf("状态应为 suspect，实为 %s", l.State)
	}
	// 宽限内心跳续期：这是摘除前的一次机会。
	if err := tr.Beat(Beat{TaskID: "task-1", Executor: "exec-a", Epoch: 1, At: 25}); err != nil {
		t.Fatal(err)
	}
	l, _ := tr.Lease("task-1")
	if l.State != StateLeased || l.Renewals != 1 {
		t.Fatalf("续期后应回到 leased 且 Renewals=1，实为 %+v", l)
	}
	// 续期后时限整体后移：t=40 不应摘除。
	if evs := tr.Tick(40); len(evs) != 0 {
		t.Fatalf("续期后 t=40 不应摘除，实为 %v", evs)
	}

	// 此后再无心跳：t=45 再次 suspect，t=55 宽限耗尽摘除。
	evs = tr.Tick(45)
	if len(evs) != 1 || evs[0].Type != EvSuspect {
		t.Fatalf("t=45 应再次 suspect，实为 %v", evs)
	}
	evs = tr.Tick(54)
	if len(evs) != 0 {
		t.Fatalf("宽限窗口内 t=54 不应摘除，实为 %v", evs)
	}
	evs = tr.Tick(55)
	if len(evs) != 1 || evs[0].Type != EvEvict || evs[0].Reason != ReasonStalled {
		t.Fatalf("t=55 应按 stalled 归因摘除，实为 %v", evs)
	}
	if tr.Counts().Evictions != 1 || tr.Counts().Suspects != 2 || tr.Counts().Renewals != 1 {
		t.Fatalf("计数不对: %+v", tr.Counts())
	}
}

func TestRenewalAtDeadlineBoundarySavesLease(t *testing.T) {
	tr, _ := NewTracker(smallCfg())
	_, _ = tr.Assign("task-1", "exec-a", 0)
	tr.Tick(20) // 进入宽限
	// 恰在摘除截止拍 t=30 先到达心跳（仿真中到达先于 Tick）。
	if err := tr.Beat(Beat{TaskID: "task-1", Executor: "exec-a", Epoch: 1, At: 30}); err != nil {
		t.Fatal(err)
	}
	if evs := tr.Tick(30); len(evs) != 0 {
		t.Fatalf("截止拍的有效续期应阻止摘除，实为 %v", evs)
	}
	if tr.Counts().Evictions != 0 {
		t.Fatal("不应发生摘除")
	}
}

func TestConnSignalSeparateFromHeartbeat(t *testing.T) {
	// 连接分路断开但应用心跳持续：绝不单独摘除。
	tr, _ := NewTracker(smallCfg())
	_, _ = tr.Assign("task-1", "exec-a", 0)
	tr.ReportConn("exec-a", false, 5)
	for tick := 1; tick <= 40; tick++ {
		if tick%10 == 0 {
			if err := tr.Beat(Beat{TaskID: "task-1", Executor: "exec-a", Epoch: 1, At: tick}); err != nil {
				t.Fatal(err)
			}
		}
		if evs := tr.Tick(tick); len(evs) != 0 {
			t.Fatalf("心跳新鲜时连接断开不应产生摘除/状态事件，tick=%d evs=%v", tick, evs)
		}
	}
	if tr.Counts().Evictions != 0 || tr.Counts().ConnDownReports != 1 {
		t.Fatalf("连接事件应记录但不摘除: %+v", tr.Counts())
	}
	if tr.ConnUp("exec-a") {
		t.Fatal("连接状态应为 down")
	}

	// 连接断 + 心跳停：摘除归因 network。
	tr2, _ := NewTracker(smallCfg())
	_, _ = tr2.Assign("task-2", "exec-b", 0)
	tr2.ReportConn("exec-b", false, 5)
	tr2.Tick(20)
	evs := tr2.Tick(30)
	if len(evs) != 1 || evs[0].Reason != ReasonNetwork {
		t.Fatalf("连接断开且心跳枯竭应归因 network，实为 %v", evs)
	}
}

func TestEvictedLeaseCannotBeRevivedByLateBeat(t *testing.T) {
	tr, _ := NewTracker(smallCfg())
	_, _ = tr.Assign("task-1", "exec-a", 0)
	tr.Tick(20)
	tr.Tick(30) // 摘除（Grace=1，截止 30 同拍完成）
	if err := tr.Beat(Beat{TaskID: "task-1", Executor: "exec-a", Epoch: 1, At: 31}); !errors.Is(err, ErrLeaseEvicted) {
		t.Fatalf("已摘除租约的迟到心跳应被拒，实为 %v", err)
	}
}

// TestEndpointCounts 是任务要求的“区间两端核对”的可重复固化：
// 在 48 个确定性情景上重放，断言两端点与外侧点的误摘/延迟发现次数。
func TestEndpointCounts(t *testing.T) {
	cfg := DefaultConfig()
	corpus := CanonicalCorpus()
	if len(corpus) != 48 {
		t.Fatalf("语料应为 48 个情景，实为 %d", len(corpus))
	}
	kinds := map[EpisodeKind]int{}
	for _, ep := range corpus {
		kinds[ep.Kind]++
	}
	if kinds[EpLong] != 20 || kinds[EpJitter] != 12 || kinds[EpCrash] != 8 || kinds[EpPartition] != 8 {
		t.Fatalf("语料构成不对: %v", kinds)
	}

	minH, maxH, pts, err := EndpointCheck(cfg, corpus)
	if err != nil {
		t.Fatal(err)
	}
	if minH != 11 || maxH != 15 {
		t.Fatalf("端点应为 11/15，实为 %d/%d", minH, maxH)
	}

	// 下端 h=11：新策略零误摘、零延迟发现；宽限机会实际救回了一批抖动/阻塞。
	low := pts[11].Guarded
	if low.FalseEvict != 0 {
		t.Fatalf("下端 h=11 误摘应为 0，实为 %d", low.FalseEvict)
	}
	if low.LateDiscover != 0 {
		t.Fatalf("下端 h=11 延迟发现应为 0，实为 %d", low.LateDiscover)
	}
	if low.MaxDetectLatency > cfg.DetectSLA {
		t.Fatalf("下端最大发现时延 %d 超过 SLA %d", low.MaxDetectLatency, cfg.DetectSLA)
	}

	// 上端 h=15：恰在 SLA 边界（K*h=45），按 >SLA 判延迟则仍为 0。
	high := pts[15].Guarded
	if high.FalseEvict != 0 {
		t.Fatalf("上端 h=15 误摘应为 0，实为 %d", high.FalseEvict)
	}
	if high.LateDiscover != 0 {
		t.Fatalf("上端 h=15 延迟发现应为 0（边界取等），实为 %d", high.LateDiscover)
	}
	if high.MaxDetectLatency != cfg.DetectSLA {
		t.Fatalf("上端最大发现时延应恰为 %d，实为 %d", cfg.DetectSLA, high.MaxDetectLatency)
	}

	// 紧邻上端外侧 h=16：K*h=48>45，16 个真故障情景全部延迟发现。
	above := pts[16].Guarded
	if above.LateDiscover != 16 {
		t.Fatalf("h=16 延迟发现应为 16（8 崩溃+8 分区），实为 %d", above.LateDiscover)
	}

	// 区间内所有点都应零延迟发现。
	for h := minH; h <= maxH; h++ {
		if p := pts[h]; p.Guarded.LateDiscover != 0 || p.Guarded.FalseEvict != 0 {
			t.Fatalf("区间内 h=%d 不应有误摘/延迟: %+v", h, p.Guarded)
		}
	}

	// 旧策略（超时=h、无宽限）在两端都大量误摘，并产生双跑风险与
	// 被 fencing 拒绝的旧心跳——复现题目描述的故障。
	legacyLow := pts[11].Legacy
	if legacyLow.FalseEvict < 20 || legacyLow.DuplicateRisk == 0 || legacyLow.StaleReject == 0 {
		t.Fatalf("旧策略 h=11 应复现大规模误摘/双跑/旧心跳: %+v", legacyLow)
	}
	legacyHigh := pts[15].Legacy
	if legacyHigh.FalseEvict < 20 {
		t.Fatalf("旧策略 h=15 应仍有大量误摘，实为 %d", legacyHigh.FalseEvict)
	}
	if legacyLow.FalseEvict <= pts[11].Guarded.FalseEvict {
		t.Fatal("新策略误摘应显著少于旧策略")
	}
}

func TestSweepLateDiscoveryStepAtUpperBound(t *testing.T) {
	pts := DefaultSweep()
	if len(pts) != 24 {
		t.Fatalf("扫描应为 h=1..24 共 24 点，实为 %d", len(pts))
	}
	for _, p := range pts {
		wantLate := 0
		if p.H >= 16 { // K=3, SLA=45 -> 3h>45
			wantLate = 16
		}
		if p.Guarded.LateDiscover != wantLate {
			t.Fatalf("h=%d 延迟发现应为 %d，实为 %d", p.H, wantLate, p.Guarded.LateDiscover)
		}
	}
}
