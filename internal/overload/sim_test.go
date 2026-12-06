package overload

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// tinyScenario 构造一个满队 + 单条高价值可降速到达的最小场景。
func tinyScenario(backlogN int, in []Event, srcs []Source) *Scenario {
	bl := make([]Event, backlogN)
	for i := range bl {
		bl[i] = Event{ID: fmt.Sprintf("BL-T-%03d", i), Topic: "t", Source: srcs[0].Name,
			Value: ValueLow, Truth: ValueLow, EnqueueAt: -1}
	}
	return &Scenario{Name: "tiny", Sources: srcs, Backlog: bl, Incoming: in}
}

func tinyCfg() Config {
	return Config{
		Cap: 4, SoftMark: 2, Drain: 2, StallTicks: 2,
		SoftTicks: 5, HardTicks: 20, EscalStep: 5,
		GradeRates: []int{100, 100, 100, 100}, TickMS: 100,
	}
}

// TestThrottleableHighValueNeverTailDropped 是“反压优先于丢弃”的最小
// 对照证明：同样的停滞满队条件下，旧版把最新高价值事件当到达者尾丢；
// 新版把它转入分级反压，消费恢复腾出空位后准入，全程不产生丢弃记录。
func TestThrottleableHighValueNeverTailDropped(t *testing.T) {
	srcs := []Source{{Name: "src.rate", Kind: ThrottleRate, BaseRate: 1}}
	high := Event{ID: "EV-HIGH-LATEST", Topic: "pay", Source: "src.rate",
		Value: ValueHigh, Truth: ValueHigh, EnqueueAt: 0}
	sc := tinyScenario(4, []Event{high}, srcs)
	cfg := tinyCfg()

	base, err := RunWithConfig(sc, cfg, ModeDropOnly, nil)
	if err != nil {
		t.Fatal(err)
	}
	if base.Drops != 1 || len(base.Records) != 1 {
		t.Fatalf("基线应尾丢 1 条，实际 drops=%d records=%d", base.Drops, len(base.Records))
	}
	r0 := base.Records[0]
	if r0.Reason != ReasonLegacyTailDrop || r0.Event.ID != "EV-HIGH-LATEST" || !r0.Event.TruthHigh() {
		t.Fatalf("基线应把高价值最新事件按时间尾丢: %+v", r0)
	}
	if base.MisDrops != 1 {
		t.Fatalf("基线误丢应为 1，实为 %d", base.MisDrops)
	}

	bp, err := RunWithConfig(sc, cfg, ModeBackpressure, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bp.Drops != 0 {
		t.Fatalf("新版在反压预算内不应丢弃，drops=%d records=%+v", bp.Drops, bp.Records)
	}
	if bp.AdmittedIn != 1 {
		t.Fatalf("高价值事件应在恢复后准入，AdmittedIn=%d", bp.AdmittedIn)
	}
	if bp.BlockMax != 2 {
		t.Fatalf("事件应阻塞 2 tick（停滞 2 tick 后消费腾出空位），BlockMax=%d", bp.BlockMax)
	}
	for _, r := range bp.Records {
		if r.Event.ID == "EV-HIGH-LATEST" {
			t.Fatal("高价值可降速事件不得出现在丢弃记录中")
		}
	}

	// 反压预算耗尽的逃生口：持续停滞、Hard=10 时，同一事件必须按
	// bp_block_timeout 回到丢弃，且记录的阻塞时长达到上沿。
	cfgHard := cfg
	cfgHard.StallTicks = 1000 // 整个仿真窗口内不恢复消费
	cfgHard.HardTicks = 10
	to, err := RunWithConfig(sc, cfgHard, ModeBackpressure, nil)
	if err != nil {
		t.Fatal(err)
	}
	if to.Drops != 1 || to.Records[0].Reason != ReasonBPTimeout {
		t.Fatalf("超阈值应转超时丢弃: drops=%d reason=%+v", to.Drops, to.Records)
	}
	if to.Records[0].BlockTicks < 10 {
		t.Fatalf("超时丢弃阻塞时长应>=Hard，实为 %d", to.Records[0].BlockTicks)
	}
}

// TestIncidentCanonicalNumbers 锁定事故复盘语料的端到端数字，
// 报告里的每个关键数都由这里的同一套代码产出。
func TestIncidentCanonicalNumbers(t *testing.T) {
	sc := IncidentScenario()
	if len(sc.Backlog) != BacklogN || len(sc.Incoming) != IncomingN {
		t.Fatalf("语料规模不对: backlog=%d incoming=%d", len(sc.Backlog), len(sc.Incoming))
	}
	newest := sc.Incoming[len(sc.Incoming)-1]
	if newest.ID != "EV-04999" || !newest.TruthHigh() {
		t.Fatalf("语料最新事件应为 EV-04999 且高价值，实为 %s value=%d", newest.ID, newest.Value)
	}

	base, err := Run(sc, ModeDropOnly, nil)
	if err != nil {
		t.Fatal(err)
	}
	if base.Drops != 5000 || base.MisDrops != 1300 {
		t.Fatalf("基线应为 5000 丢/1300 误丢，实为 %d/%d", base.Drops, base.MisDrops)
	}
	if got := base.MisShare; absFloat(got-0.26) > 1e-9 {
		t.Fatalf("基线误丢占比应为 0.26，实为 %.4f", got)
	}
	for _, r := range base.Records {
		if r.Reason != ReasonLegacyTailDrop {
			t.Fatalf("基线只能有尾丢记录，出现 %s", r.Reason)
		}
	}
	if base.Records[len(base.Records)-1].Event.ID != newest.ID {
		t.Fatal("基线最后一条丢弃应是最新到达事件 EV-04999")
	}

	bp, err := Run(sc, ModeBackpressure, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("基线(只丢弃): drops=%d mis=%d share=%.4f", base.Drops, base.MisDrops, base.MisShare)
	t.Logf("新版(先反压): drops=%d mis=%d evict=%d timeout=%d blockSum=%d blockMax=%d avg=%.2f",
		bp.Drops, bp.MisDrops, bp.DropByReason[ReasonValueEvict], bp.DropByReason[ReasonBPTimeout],
		bp.BlockSum, bp.BlockMax, bp.BlockAvg)
	if bp.Drops != 1250 || bp.MisDrops != 0 || bp.ValueHighDrop != 0 {
		t.Fatalf("推荐区间下新版应为 1250 次价值淘汰、0 误丢，实为 drops=%d mis=%d high=%d",
			bp.Drops, bp.MisDrops, bp.ValueHighDrop)
	}
	if bp.DropByReason[ReasonValueEvict] != 1250 ||
		bp.DropByReason[ReasonBPTimeout] != 0 ||
		bp.DropByReason[ReasonUnthrottleable] != 0 {
		t.Fatalf("丢弃原因分布不对: %v", bp.DropByReason)
	}
	if bp.BlockMax != 125 {
		t.Fatalf("实测最大阻塞应锁定为 125 tick，实为 %d", bp.BlockMax)
	}

	incomingByID := map[string]Event{}
	for _, e := range sc.Incoming {
		incomingByID[e.ID] = e
	}
	for _, r := range bp.Records {
		if r.Mode != ModeBackpressure || r.PolicyVersion != PolicyVersion {
			t.Fatalf("记录版本/模式不对: %+v", r)
		}
		if len(r.Event.ID) < 3 || r.Event.ID[:3] != "BL-" {
			t.Fatalf("推荐配置下被淘汰的应是积压低价值项，出现 %s", r.Event.ID)
		}
		if r.ReplacementID == "" {
			t.Fatalf("价值淘汰记录必须带顶替者 ID: %+v", r)
		}
		rep, ok := incomingByID[r.ReplacementID]
		if !ok {
			t.Fatalf("顶替者 %s 不在语料中", r.ReplacementID)
		}
		if rep.Source != "src.sync3p" {
			t.Fatalf("价值淘汰应由不可降速源触发，顶替者源=%s", rep.Source)
		}
		if r.Event.TruthHigh() {
			t.Fatalf("被淘汰的积压项不应是高价值: %s", r.Event.ID)
		}
	}
	for _, r := range bp.Records {
		if r.Event.ID == newest.ID {
			t.Fatal("最新高价值事件 EV-04999 在新版中不得被丢")
		}
	}
}

// TestBackpressurePrecedenceInvariant 逐条记录核对“反压优先于丢弃”：
// BP 模式的每条丢弃只能来自阈值耗尽（bp_block_timeout，且阻塞确实>=Hard）
// 或不可降速/价值感知路径。
func TestBackpressurePrecedenceInvariant(t *testing.T) {
	sc := IncidentScenario()
	bp, err := Run(sc, ModeBackpressure, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(bp.Records) != bp.Drops {
		t.Fatal("记录数与丢弃数不一致")
	}
	for _, r := range bp.Records {
		switch r.Reason {
		case ReasonBPTimeout:
			if r.BlockTicks < r.HardTicks {
				t.Errorf("超时记录 %s 阻塞 %d < Hard %d", r.Event.ID, r.BlockTicks, r.HardTicks)
			}
		case ReasonValueEvict, ReasonUnthrottleable:
			// 合法的“不能降速才丢/价值裁决”路径。
		default:
			t.Errorf("BP 模式出现违反优先级的丢弃原因: %s (rec=%+v)", r.Reason, r)
		}
	}
}

// TestRandomCorpusInvariant 在多份随机语料与多组阈值上重复同一不变量，
// 证明结论不依赖事故语料的特定周期构造。
func TestRandomCorpusInvariant(t *testing.T) {
	srcs := canonicalSources
	for seed := int64(1); seed <= 6; seed++ {
		in := GenerateIncoming(seed, 240, 24, srcs)
		bl := make([]Event, 64)
		for i := range bl {
			v := ValueLow
			if i%7 == 0 {
				v = ValueHigh
			}
			bl[i] = Event{ID: "RBL", Source: srcs[i%len(srcs)].Name, Value: v, Truth: v, EnqueueAt: -i}
		}
		sc := &Scenario{Name: "rand", Sources: srcs, Backlog: bl, Incoming: in}
		cfg := Config{
			Cap: 80, SoftMark: 60, Drain: 4, StallTicks: 0,
			SoftTicks: 6, HardTicks: 12, EscalStep: 3,
			GradeRates: []int{1000, 12, 6, 3}, TickMS: 100,
		}
		base, err := RunWithConfig(sc, cfg, ModeDropOnly, nil)
		if err != nil {
			t.Fatalf("seed=%d baseline: %v", seed, err)
		}
		for _, r := range base.Records {
			if r.Reason != ReasonLegacyTailDrop {
				t.Fatalf("seed=%d 基线出现非尾丢原因 %s", seed, r.Reason)
			}
		}
		for _, hard := range []int{12, 40} {
			c := cfg
			c.HardTicks = hard
			bp, err := RunWithConfig(sc, c, ModeBackpressure, nil)
			if err != nil {
				t.Fatalf("seed=%d hard=%d bp: %v", seed, hard, err)
			}
			if len(bp.Records) != bp.Drops {
				t.Fatalf("seed=%d hard=%d 记录数不一致", seed, hard)
			}
			for _, r := range bp.Records {
				switch r.Reason {
				case ReasonBPTimeout:
					if r.BlockTicks < hard {
						t.Errorf("seed=%d 超时记录阻塞 %d < hard %d", seed, r.BlockTicks, hard)
					}
				case ReasonValueEvict, ReasonUnthrottleable:
				default:
					t.Errorf("seed=%d 非法原因 %s", seed, r.Reason)
				}
			}
			// 回放计数必须与记录中的真实价值标签一致。
			if bp.Replay.MisDrop != countTruthHigh(bp.Records) {
				t.Fatalf("seed=%d hard=%d 回放误丢计数不一致", seed, hard)
			}
		}
	}
}

// TestSweepMonotoneAndEndpointDeltas 锁定扫描单调性与区间两端差值。
func TestSweepMonotoneAndEndpointDeltas(t *testing.T) {
	sc := IncidentScenario()
	grid := []int{60, 80, 100, 120, 140, 160, 200, 260}
	pts, err := SweepHard(sc, 40, grid)
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != len(grid) {
		t.Fatalf("扫描点数=%d want %d", len(pts), len(grid))
	}
	for i := 1; i < len(pts); i++ {
		if pts[i].Drops > pts[i-1].Drops {
			t.Errorf("H=%d 丢弃数应随阈值增大不增: %d > %d", pts[i].HardTicks, pts[i].Drops, pts[i-1].Drops)
		}
		if pts[i].MisDrops > pts[i-1].MisDrops {
			t.Errorf("H=%d 误丢数应随阈值增大不增: %d > %d", pts[i].HardTicks, pts[i].MisDrops, pts[i-1].MisDrops)
		}
	}
	// 膝点：网格中第一个误丢触底（0）的位置是 140。
	if pts[4].HardTicks != 140 || pts[4].MisDrops != 0 {
		t.Fatalf("膝点应为 H=140 且误丢 0，实为 H=%d mis=%d", pts[4].HardTicks, pts[4].MisDrops)
	}

	ep, err := EndpointDelta(sc, 40, 140)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("区间两端: 下沿 mis=%d drops=%d blockSum=%d blockMax=%d | 上沿 mis=%d drops=%d blockSum=%d blockMax=%d",
		ep.Lower.Point.MisDrops, ep.Lower.Point.Drops, ep.Lower.Point.BlockSumTicks, ep.Lower.Point.BlockMaxTicks,
		ep.Upper.Point.MisDrops, ep.Upper.Point.Drops, ep.Upper.Point.BlockSumTicks, ep.Upper.Point.BlockMaxTicks)
	t.Logf("差值: ΔMisDrop=%d ΔDrops=%d ΔBlockSum=%d tick ΔBlockMax=%d tick",
		ep.DeltaMisDrops, ep.DeltaDrops, ep.DeltaBlockSum, ep.DeltaBlockMax)
	if ep.Lower.Point.MisDrops != 750 || ep.Upper.Point.MisDrops != 0 {
		t.Fatalf("两端误丢 golden 不对: lower=%d upper=%d", ep.Lower.Point.MisDrops, ep.Upper.Point.MisDrops)
	}
	if ep.DeltaMisDrops != 750 {
		t.Fatalf("ΔMisDrops=%d want 750", ep.DeltaMisDrops)
	}
	if ep.DeltaDrops != 2250 {
		t.Fatalf("ΔDrops=%d want 2250", ep.DeltaDrops)
	}
	if ep.DeltaBlockSum != 280890 {
		t.Fatalf("ΔBlockSum=%d want 280890", ep.DeltaBlockSum)
	}
	if ep.DeltaBlockMax != 84 {
		t.Fatalf("ΔBlockMax=%d want 84", ep.DeltaBlockMax)
	}
	if ep.DeltaMisDrops < 0 || ep.DeltaBlockSum < 0 {
		t.Fatal("区间两端差值符号应非负")
	}
}

// TestRunAnalysisWritesReplayableArtifacts 跑完整报告流水线并校验产物，
// 且重复运行不会让 JSONL 累积旧记录（回归追加污染）。
func TestRunAnalysisWritesReplayableArtifacts(t *testing.T) {
	dir := t.TempDir()
	a, err := RunAnalysis(dir)
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range a.Paths {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("产物 %s 不存在(%s): %v", name, p, err)
		}
	}
	recs, err := ReadJSONL(a.Paths["bp_records"])
	if err != nil {
		t.Fatal(err)
	}
	rep := Replay(recs)
	if rep.Total != 1250 || rep.MisDrop != 0 || rep.Correct != 1250 {
		t.Fatalf("文件回放结果不对: total=%d correct=%d mis=%d", rep.Total, rep.Correct, rep.MisDrop)
	}
	md, err := os.ReadFile(a.Paths["report_md"])
	if err != nil {
		t.Fatal(err)
	}
	text := string(md)
	for _, want := range []string{"26.0%", "1300/5000", "ΔMisDrop", "750", "280890", "EV-04999"} {
		if !strings.Contains(text, want) {
			t.Errorf("报告缺少关键内容 %q", want)
		}
	}

	// 重跑一次：JSONL 必须被重写而不是追加。
	if _, err := RunAnalysis(dir); err != nil {
		t.Fatal(err)
	}
	recs2, err := ReadJSONL(a.Paths["bp_records"])
	if err != nil {
		t.Fatal(err)
	}
	if len(recs2) != 1250 {
		t.Fatalf("重跑后记录数=%d，应为 1250（旧记录未清理）", len(recs2))
	}
}

func countTruthHigh(rs []*DropRecord) int {
	n := 0
	for _, r := range rs {
		if r.Event.TruthHigh() {
			n++
		}
	}
	return n
}

func absFloat(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}
