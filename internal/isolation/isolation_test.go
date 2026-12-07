package isolation

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustRun(t *testing.T, p Params, cfg *Config) *Result {
	t.Helper()
	r, err := Run(p, cfg)
	if err != nil {
		t.Fatalf("Run 失败：%v", err)
	}
	return r
}

// TestDefaultConfigTieredByTableName 验证窗口按表名配置且按表级分级：
// 流水放宽（900s），汇总严格（2400/3600s），未知表走 fallback。
func TestDefaultConfigTieredByTableName(t *testing.T) {
	cfg := DefaultConfig()
	for _, name := range []string{"flow_event", "flow_order", "sum_order_minute", "sum_daily"} {
		p, exact := cfg.PolicyFor(name)
		if !exact {
			t.Fatalf("表 %s 应有按表名的显式策略", name)
		}
		if p.WindowSec <= 0 || !p.Queue {
			t.Fatalf("表 %s 策略异常：%+v", name, p)
		}
	}
	if got := cfg.WindowFor("flow_event"); got != 900 {
		t.Fatalf("flow_event 窗口应为 900，got %d", got)
	}
	if got := cfg.WindowFor("sum_order_minute"); got != 2400 {
		t.Fatalf("sum_order_minute 窗口应为 2400，got %d", got)
	}
	if got := cfg.WindowFor("sum_daily"); got != 3600 {
		t.Fatalf("sum_daily 窗口应为 3600，got %d", got)
	}
	if cfg.WindowFor("flow_event") >= cfg.WindowFor("sum_order_minute") {
		t.Fatal("流水窗口必须比汇总窗口宽松（更短）")
	}

	// 按表名覆盖：把 flow_event 单独调短，其他表不动。
	custom, err := NewConfig([]Policy{
		{Table: "flow_event", Tier: TierFlow, WindowSec: 300, Queue: true},
		{Table: "flow_order", Tier: TierFlow, WindowSec: 900, Queue: true},
		{Table: "sum_order_minute", Tier: TierSummary, WindowSec: 2400, Queue: true},
		{Table: "sum_daily", Tier: TierSummary, WindowSec: 3600, Queue: true},
	}, Policy{Table: "*", Tier: TierFlow, WindowSec: 600, Queue: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := custom.WindowFor("flow_event"); got != 300 {
		t.Fatalf("按表名覆盖失败：%d", got)
	}
	if got := custom.WindowFor("flow_order"); got != 900 {
		t.Fatalf("未覆盖的同名级表应保持 900：%d", got)
	}
	if got := custom.WindowFor("unknown_table"); got != 600 {
		t.Fatalf("未知表应走 fallback=600：%d", got)
	}
}

func TestPolicyValidation(t *testing.T) {
	bad := []Policy{
		{Table: "", Tier: TierFlow, WindowSec: 10},
		{Table: "x", Tier: "weird", WindowSec: 10},
		{Table: "x", Tier: TierFlow, WindowSec: -1},
		{Table: "x", Tier: TierSummary, GateHoldSec: -2},
	}
	for _, p := range bad {
		if err := p.Validate(); err == nil {
			t.Fatalf("非法策略应报错：%+v", p)
		}
	}
	_, err := NewConfig(
		[]Policy{
			{Table: "a", Tier: TierFlow, WindowSec: 1},
			{Table: "a", Tier: TierFlow, WindowSec: 2},
		},
		Policy{Table: "*", Tier: TierFlow, WindowSec: 1},
	)
	if err == nil {
		t.Fatal("重复表名应报错")
	}
}

// TestAvoidWindowsList 核对窗口边界与钟面渲染（T0=2026-12-08 02:00:00 +08）。
func TestAvoidWindowsList(t *testing.T) {
	cfg := DefaultConfig()
	ws := cfg.AvoidWindows(0, []string{"sum_daily", "flow_event", "flow_order", "sum_order_minute"})
	if len(ws) != 4 {
		t.Fatalf("应有 4 条窗口，got %d", len(ws))
	}
	if ws[0].Table != "flow_event" {
		t.Fatalf("窗口应按表名排序，首条为 flow_event，got %s", ws[0].Table)
	}
	by := map[string]AvoidWindow{}
	for _, w := range ws {
		by[w.Table] = w
	}
	fe := by["flow_event"]
	if fe.DataFrom != -900 || fe.DataTo != 0 || fe.WallFrom != 0 || fe.WallTo != 900 {
		t.Fatalf("流水窗口边界错误：%+v", fe)
	}
	if Clock(fe.DataFrom) != "01:45:00" || Clock(fe.DataTo) != "02:00:00" {
		t.Fatalf("流水钟面区间错误：%s~%s", Clock(fe.DataFrom), Clock(fe.DataTo))
	}
	sd := by["sum_daily"]
	if sd.DataFrom != -3600 || sd.DataTo != 0 || sd.WallTo != 3600 {
		t.Fatalf("日汇总窗口边界错误：%+v", sd)
	}
	if Clock(sd.DataFrom) != "01:00:00" || Clock(sd.DataTo) != "02:00:00" {
		t.Fatalf("日汇总钟面区间错误：%s~%s", Clock(sd.DataFrom), Clock(sd.DataTo))
	}
	if sd.WindowSec <= fe.WindowSec {
		t.Fatal("汇总隔离窗口必须严格大于流水")
	}
}

// TestBaselineReproduces28Percent 用确定性仿真复现现场两成八，并核对十分钟量级延迟。
func TestBaselineReproduces28Percent(t *testing.T) {
	p := CanonicalParams(20261208)
	p.Mode = ModeUnisolated
	r := mustRun(t, p, DefaultConfig())
	if r.LiveTotal != 4800 {
		t.Fatalf("实时写入总数应为 4800，got %d", r.LiveTotal)
	}
	if r.Overwritten != 1367 {
		t.Fatalf("canonical 种子覆盖条数应为标定值 1367，got %d（占比 %.4f）", r.Overwritten, r.OverwriteRatio)
	}
	if r.OverwriteRatio < 0.26 || r.OverwriteRatio > 0.31 {
		t.Fatalf("canonical 覆盖占比应接近 0.28，got %.4f", r.OverwriteRatio)
	}
	if len(r.Collisions) == 0 {
		t.Fatal("应保留覆盖明细")
	}
	// 多种子均值稳定在两成八附近。
	var sum float64
	for _, seed := range []int64{1, 2, 3, 4, 5, 11, 22, 33, 77, 20261208} {
		q := CanonicalParams(seed)
		q.Mode = ModeUnisolated
		rr := mustRun(t, q, DefaultConfig())
		sum += rr.OverwriteRatio
	}
	if mean := sum / 10; mean < 0.27 || mean > 0.30 {
		t.Fatalf("10 种子均值应≈0.28，got %.4f", mean)
	}
	// 流水表受害记录的覆盖延迟在 10 分钟量级（滞后参数 600±120 的真实回放口径）。
	var delayW float64
	var victims int
	for _, m := range r.PerTable {
		if m.Tier == TierFlow {
			delayW += m.ClobberDelayMean * float64(m.Overwritten)
			victims += m.Overwritten
		}
	}
	flowMean := delayW / float64(victims)
	if flowMean < 350 || flowMean > 700 {
		t.Fatalf("流水覆盖延迟均值应在约 10 分钟量级，got %.0fs", flowMean)
	}
}

// TestIsolatedZeroOverwrite 是核心核对：分级窗口+队列后覆盖条数为 0，
// 且 1536 笔竞争回填全部被窗口判为避让而跳过。
func TestIsolatedZeroOverwrite(t *testing.T) {
	p := CanonicalParams(20261208)
	p.Mode = ModeIsolated
	r := mustRun(t, p, DefaultConfig())
	if r.Overwritten != 0 || r.OverwriteRatio != 0 {
		t.Fatalf("完整隔离后覆盖应为 0：count=%d ratio=%.4f", r.Overwritten, r.OverwriteRatio)
	}
	const raceWrites = 768 + 384 + 288 + 96 // Cover=0.32 下各表竞争回填写数
	if r.BfSkippedByWindow != raceWrites {
		t.Fatalf("窗口跳过的竞争回填应为 %d，got %d", raceWrites, r.BfSkippedByWindow)
	}
	if r.BfExecuted != 2160 { // 1200+600+300+60 安全冷分区写
		t.Fatalf("本轮应仍执行 2160 笔安全回填，got %d", r.BfExecuted)
	}
	if r.Queued <= 1000 || r.MaxQueueDepth < 500 {
		t.Fatalf("队列应暂存大量隔离期实时写：queued=%d depth=%d", r.Queued, r.MaxQueueDepth)
	}
	if r.QueueHoldMaxSec < 3500 || r.QueueHoldMaxSec > 3600 {
		t.Fatalf("日汇总闸门保持应接近 3600s：%d", r.QueueHoldMaxSec)
	}
	if r.DrainSec != 30 { // sum_daily 300 条 / 10 条每秒
		t.Fatalf("回放耗时应为 30s，got %d", r.DrainSec)
	}
	if r.ElapsedSec != 3629 { // 最后一笔为日汇总队列回放 3600+29
		t.Fatalf("端到端总耗时应为 3629s，got %d", r.ElapsedSec)
	}
	for _, m := range r.PerTable {
		if m.Overwritten != 0 || m.Ratio != 0 {
			t.Fatalf("表 %s 隔离后仍有覆盖：%d %.4f", m.Table, m.Overwritten, m.Ratio)
		}
	}
}

// TestGateQueueFIFO 直接核对队列判定、FIFO 顺序与回放时刻。
func TestGateQueueFIFO(t *testing.T) {
	live := []*Write{
		{Seq: 0, Table: "t", Source: SourceLive, At: 10, ApplyAt: 10},
		{Seq: 1, Table: "t", Source: SourceLive, At: 5, ApplyAt: 5},
		{Seq: 2, Table: "t", Source: SourceLive, At: 150, ApplyAt: 150}, // 闸门区间外
		{Seq: 3, Table: "other", Source: SourceLive, At: 1, ApplyAt: 1}, // 别的表
	}
	pol := Policy{Table: "t", Tier: TierFlow, WindowSec: 100, Queue: true, GateHoldSec: 100, DrainRatePerSec: 1}
	applyGate(live, "t", pol, 0, &TableMetrics{})
	if !live[0].Queued || !live[1].Queued {
		t.Fatal("闸门区间内的实时写应入队")
	}
	if live[2].Queued || live[3].Queued {
		t.Fatal("区间外或其他表的写不应入队")
	}
	// 排序后队首是 At=5（Seq=1），在 gateEnd=100 回放；At=10（Seq=0）顺延 1s。
	if live[1].ApplyAt != 100 || live[1].ReleaseAt != 100 || live[1].EnqueueAt != 5 {
		t.Fatalf("队首回放参数错误：%+v", live[1])
	}
	if live[0].ApplyAt != 101 {
		t.Fatalf("FIFO 第二条应在 101 回放，got %d", live[0].ApplyAt)
	}
}

// TestAblationsComplementarity 验证两个机制的分工：
// 窗口单独即可归零（时间隔离是根除手段）；队列单独只能减少、不能根除；完整隔离最优。
func TestAblationsComplementarity(t *testing.T) {
	cfg := DefaultConfig()
	run := func(mode Mode, seed int64) *Result {
		p := CanonicalParams(seed)
		p.Mode = mode
		return mustRun(t, p, cfg)
	}
	u := run(ModeUnisolated, 20261208)
	win := run(ModeWindowOnly, 20261208)
	q := run(ModeQueueOnly, 20261208)
	iso := run(ModeIsolated, 20261208)

	if u.Overwritten < 1000 {
		t.Fatalf("不隔离基线覆盖应上千条，got %d", u.Overwritten)
	}
	if win.Overwritten != 0 {
		t.Fatalf("仅窗口裁剪就应归零，got %d", win.Overwritten)
	}
	if !(q.Overwritten > 0 && q.Overwritten < u.Overwritten) {
		t.Fatalf("仅队列应部分缓解：queue=%d unisolated=%d", q.Overwritten, u.Overwritten)
	}
	if iso.Overwritten != 0 {
		t.Fatalf("完整隔离应归零，got %d", iso.Overwritten)
	}
	// 配对性质：任意种子下隔离占比不高于不隔离。
	for _, seed := range []int64{1, 2, 3, 42} {
		uu := run(ModeUnisolated, seed)
		ii := run(ModeIsolated, seed)
		if ii.OverwriteRatio > uu.OverwriteRatio {
			t.Fatalf("种子 %d 隔离反而更差：%.4f > %.4f", seed, ii.OverwriteRatio, uu.OverwriteRatio)
		}
	}
}

// TestSweepPeakRatio 验证扫描产出的峰值是占比口径，且推荐窗口在小网格内归零。
func TestSweepPeakRatio(t *testing.T) {
	base := CanonicalParams(20261208)
	sw := Sweep(base, QuickGrid())
	if len(sw.WindowGrid) != len(QuickGrid().FlowWindows)*len(QuickGrid().SummaryWindows) {
		t.Fatalf("WindowGrid 行数不对：%d", len(sw.WindowGrid))
	}
	if sw.RecommendedFlow != 1500 || sw.RecommendedSummary != 2400 {
		t.Fatalf("快速网格推荐应为 1500/2400，got %d/%d", sw.RecommendedFlow, sw.RecommendedSummary)
	}
	for _, row := range sw.WindowGrid {
		if row.PeakRatio < 0 || row.PeakRatio > 1 {
			t.Fatalf("峰值占比越界：%+v", row)
		}
	}
	// 推荐配置在全部抖动档/种子下隔离峰值必须为 0。
	for _, j := range sw.JitterCurve {
		if j.IsolatedPeakRatio != 0 || j.IsolatedPeakCount != 0 {
			t.Fatalf("推荐窗口下抖动 %d 的隔离峰值应为 0：%.4f/%d",
				j.JitterAddSec, j.IsolatedPeakRatio, j.IsolatedPeakCount)
		}
		if j.UnisolatedPeakRatio < 0.2 {
			t.Fatalf("不隔离抖动曲线应保持约 28%%：%+v", j)
		}
	}
	// 显式核对一个欠窗口组合 (Wf=0,Ws=0) 一定有覆盖（证明网格有区分度）。
	var zeroWindow *WindowRow
	for i := range sw.WindowGrid {
		if sw.WindowGrid[i].FlowWindow == 0 && sw.WindowGrid[i].SummaryWindow == 0 {
			zeroWindow = &sw.WindowGrid[i]
		}
	}
	if zeroWindow == nil || zeroWindow.PeakOverwrite == 0 {
		t.Fatal("零窗口组合应出现覆盖，网格缺少区分度")
	}
}

// TestGenerateDeterministic 同参数同种子必须生成同一事件流。
func TestGenerateDeterministic(t *testing.T) {
	p := CanonicalParams(7)
	s1, err := Generate(p)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := Generate(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(s1.Live) != len(s2.Live) || len(s1.BF) != len(s2.BF) {
		t.Fatal("事件条数不一致")
	}
	for i := range s1.Live {
		if s1.Live[i].Key != s2.Live[i].Key || s1.Live[i].At != s2.Live[i].At || s1.Live[i].Gen != s2.Live[i].Gen {
			t.Fatalf("实时事件 %d 不确定：%+v vs %+v", i, s1.Live[i], s2.Live[i])
		}
	}
}

// TestReportWriteArtifacts 端到端构建报告并落盘 JSON/Markdown，校验关键内容。
func TestReportWriteArtifacts(t *testing.T) {
	rpt := BuildReport(20261208, QuickGrid())
	dir := t.TempDir()
	mdPath, jsonPath, err := WriteReports(dir, rpt)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(mdPath) != "isolation-report.md" || filepath.Base(jsonPath) != "isolation-report.json" {
		t.Fatalf("产物文件名错误：%s %s", mdPath, jsonPath)
	}
	md, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"两版对照", "回填该避开哪些时间段", "01:45:00", "02:00:00", "峰值用占比", "flow_event", "sum_daily"} {
		if !strings.Contains(string(md), want) {
			t.Fatalf("Markdown 报告缺少关键内容 %q", want)
		}
	}
	jb, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(jb, &decoded); err != nil {
		t.Fatalf("JSON 非法：%v", err)
	}
	if _, ok := decoded["comparison"]; !ok {
		t.Fatal("JSON 缺少 comparison")
	}
	if _, ok := decoded["sweep"]; !ok {
		t.Fatal("JSON 缺少 sweep")
	}
	if rpt.Robust.Overwritten != 0 {
		t.Fatal("推荐窗口复核必须归零")
	}
}

// TestRunRejectsBadParams 非法参数应返回错误而非 panic。
func TestRunRejectsBadParams(t *testing.T) {
	if _, err := Run(Params{Seed: 1}, DefaultConfig()); err == nil {
		t.Fatal("空表配置应报错")
	}
	p := CanonicalParams(1)
	p.Tables[0].Cover = 1.5
	if _, err := Run(p, DefaultConfig()); err == nil {
		t.Fatal("Cover 越界应报错")
	}
}
