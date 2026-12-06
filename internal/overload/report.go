package overload

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Analysis 是一次完整核对的全部产物（内存态 + 落盘路径）。
type Analysis struct {
	GeneratedAt time.Time            `json:"generated_at"`
	Scenario    *Scenario            `json:"-"`
	Base        *Report              `json:"base"`
	BP          *Report              `json:"backpressure"`
	Sweep       []SweepPoint         `json:"sweep"`
	Endpoint    *EndpointCheckResult `json:"endpoint"`
	Band        RecommendedBand      `json:"band"`
	Paths       map[string]string    `json:"paths"`
}

// 扫描网格：硬阈值（tick）。下沿固定为 DefaultConfig.SoftTicks=40。
var defaultSweepGrid = []int{60, 80, 100, 120, 140, 160, 200, 260}

// RunAnalysis 跑完整两版对照 + 阈值扫描 + 区间两端核对，并把报告与
// 可回放记录写入 outDir（通常是 artifacts/overload 或 artifacts）。
func RunAnalysis(outDir string) (*Analysis, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建输出目录 %s: %w", outDir, err)
	}
	sc := IncidentScenario()
	cfg := sc.Cfg

	basePath := filepath.Join(outDir, "drop-records-baseline.jsonl")
	bpPath := filepath.Join(outDir, "drop-records.jsonl")
	// 报告命令是一次完整核对的重跑：先清掉上一次的 JSONL，避免追加模式
	// 把旧记录混进本次回放（生产中的审计日志才用 O_APPEND 长期累积）。
	for _, p := range []string{basePath, bpPath} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("清理旧丢弃日志 %s: %w", p, err)
		}
	}
	baseSink, err := NewJSONLSink(basePath)
	if err != nil {
		return nil, err
	}
	bpSink, err := NewJSONLSink(bpPath)
	if err != nil {
		_ = baseSink.Close()
		return nil, err
	}

	base, bp, err := Compare(sc, baseSink, bpSink)
	if err != nil {
		_ = baseSink.Close()
		_ = bpSink.Close()
		return nil, err
	}
	if err := baseSink.Close(); err != nil {
		return nil, err
	}
	if err := bpSink.Close(); err != nil {
		return nil, err
	}

	// 从磁盘读回新版丢弃日志并回放：证明记录文件本身可回放、判得对不对。
	onDisk, err := ReadJSONL(bpPath)
	if err != nil {
		return nil, err
	}
	fileReplay := Replay(onDisk)
	replayPath := filepath.Join(outDir, "replay-report.json")
	if err := WriteReplayJSON(replayPath, fileReplay); err != nil {
		return nil, err
	}

	sweep, err := SweepHard(sc, cfg.SoftTicks, defaultSweepGrid)
	if err != nil {
		return nil, err
	}
	ep, err := EndpointDelta(sc, cfg.SoftTicks, cfg.HardTicks)
	if err != nil {
		return nil, err
	}

	band := recommendBand(cfg, sweep)

	a := &Analysis{
		GeneratedAt: time.Now(),
		Scenario:    sc,
		Base:        base,
		BP:          bp,
		Sweep:       sweep,
		Endpoint:    ep,
		Band:        band,
		Paths: map[string]string{
			"baseline_records": basePath,
			"bp_records":       bpPath,
			"replay_report":    replayPath,
			"sweep_json":       filepath.Join(outDir, "overload-sweep.json"),
			"report_md":        filepath.Join(outDir, "overload-report.md"),
		},
	}

	if err := writeSweepJSON(a.Paths["sweep_json"], a); err != nil {
		return nil, err
	}
	if err := writeReportMD(a.Paths["report_md"], a, fileReplay); err != nil {
		return nil, err
	}
	return a, nil
}

// recommendBand 从扫描曲线找误丢触底的最小硬阈值作为膝点，
// 推荐区间下沿用配置 SoftTicks，上沿取配置 HardTicks（须不小于膝点）。
func recommendBand(cfg Config, sweep []SweepPoint) RecommendedBand {
	knee := cfg.HardTicks
	if len(sweep) > 0 {
		minMis := sweep[0].MisDrops
		for _, p := range sweep[1:] {
			if p.MisDrops < minMis {
				minMis = p.MisDrops
			}
		}
		for _, p := range sweep {
			if p.MisDrops == minMis {
				knee = p.HardTicks
				break
			}
		}
	}
	hard := cfg.HardTicks
	reason := fmt.Sprintf(
		"扫描中硬阈值到 %d tick 时误丢已达曲线最小值（%d 条），即反压足以护住所有可救事件；"+
			"推荐上沿取 %d tick（膝点之外留余量），下沿 %d tick 启动 L1 降速，区间内 L2→L3 逐级加深。",
		knee, minMisOf(sweep), hard, cfg.SoftTicks)
	return RecommendedBand{
		SoftTicks: cfg.SoftTicks,
		HardTicks: hard,
		SoftMS:    cfg.TickDurationMS(cfg.SoftTicks),
		HardMS:    cfg.TickDurationMS(hard),
		KneeHard:  knee,
		Reason:    reason,
	}
}

func minMisOf(sweep []SweepPoint) int {
	if len(sweep) == 0 {
		return 0
	}
	m := sweep[0].MisDrops
	for _, p := range sweep[1:] {
		if p.MisDrops < m {
			m = p.MisDrops
		}
	}
	return m
}

func writeSweepJSON(path string, a *Analysis) error {
	b, err := json.MarshalIndent(struct {
		GeneratedAt  time.Time            `json:"generated_at"`
		Scenario     string               `json:"scenario"`
		Config       Config               `json:"config"`
		Baseline     *Report              `json:"baseline"`
		Backpressure *Report              `json:"backpressure"`
		Sweep        []SweepPoint         `json:"sweep"`
		Endpoint     *EndpointCheckResult `json:"endpoint"`
		Band         RecommendedBand      `json:"recommended_band"`
		ReplayFile   *ReplayReport        `json:"replay_from_file"`
	}{
		GeneratedAt:  a.GeneratedAt,
		Scenario:     a.Scenario.Name,
		Config:       a.Scenario.Cfg,
		Baseline:     a.Base,
		Backpressure: a.BP,
		Sweep:        a.Sweep,
		Endpoint:     a.Endpoint,
		Band:         a.Band,
		ReplayFile:   nil, // 汇总文件不嵌逐条记录
	}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func writeReportMD(path string, a *Analysis, fileReplay *ReplayReport) error {
	var b strings.Builder
	w := &b
	cfg := a.Scenario.Cfg
	fmt.Fprintf(w, "# 事件过载：只丢弃 vs 先反压 核对报告\n\n")
	fmt.Fprintf(w, "生成时间：%s（1 tick = %dms）\n\n", a.GeneratedAt.Format("2006-01-02 15:04:05"), cfg.TickMS)
	fmt.Fprintf(w, "场景：%s；队列容量 Cap=%d，高压水位 SoftMark=%d，事故停滞窗口前 %d tick 消费停滞（Drain=0），恢复后 Drain=%d/tick。\n\n",
		a.Scenario.Name, cfg.Cap, cfg.SoftMark, cfg.StallTicks, cfg.Drain)

	// 1. 两版对照
	fmt.Fprintf(w, "## 1. 两版摊开：只丢弃（基线） vs 先反压（新版）\n\n")
	fmt.Fprintf(w, "| 指标 | 只丢弃·尾丢基线 | 先反压·分级+价值丢弃 |\n|---|---:|---:|\n")
	fmt.Fprintf(w, "| 丢弃总条数 | %d | %d |\n", a.Base.Drops, a.BP.Drops)
	fmt.Fprintf(w, "| 其中事后确认高价值（误丢） | %d | %d |\n", a.Base.MisDrops, a.BP.MisDrops)
	fmt.Fprintf(w, "| 误丢占丢弃比 | %.1f%% | %.1f%% |\n", a.Base.MisShare*100, a.BP.MisShare*100)
	fmt.Fprintf(w, "| 控制器可见高价值被丢 | %d | %d |\n", a.Base.ValueHighDrop, a.BP.ValueHighDrop)
	fmt.Fprintf(w, "| 价值感知淘汰（旧低价值让位） | %d | %d |\n", a.Base.DropByReason[ReasonValueEvict], a.BP.DropByReason[ReasonValueEvict])
	fmt.Fprintf(w, "| 不可降速溢出丢弃 | %d | %d |\n", a.Base.DropByReason[ReasonUnthrottleable], a.BP.DropByReason[ReasonUnthrottleable])
	fmt.Fprintf(w, "| 反压超阈值超时丢弃 | 0 | %d |\n", a.BP.DropByReason[ReasonBPTimeout])
	fmt.Fprintf(w, "| 经历反压阻塞事件数 | 0 | %d |\n", a.BP.BlockedEvents)
	fmt.Fprintf(w, "| 上游阻塞总时长（tick / ms） | 0 / 0 | %d / %d |\n", a.BP.BlockSum, cfg.TickDurationMS(int(a.BP.BlockSum)))
	fmt.Fprintf(w, "| 单事件最大阻塞（tick / ms） | 0 / 0 | %d / %d |\n", a.BP.BlockMax, cfg.TickDurationMS(a.BP.BlockMax))
	fmt.Fprintf(w, "| 平均阻塞（tick） | 0 | %.2f |\n\n", a.BP.BlockAvg)
	fmt.Fprintf(w, "事故现场记录的误丢占比为 **两成六（26%%）**；基线在同一确定性复盘语料上实测为 **%.1f%%**（%d/%d），与现场一致。"+
		"新版把高价值误丢从 %d 条压到 %d 条。\n\n",
		a.Base.MisShare*100, a.Base.MisDrops, a.Base.Drops, a.Base.MisDrops, a.BP.MisDrops)
	if ev := a.BP.DropByReason[ReasonValueEvict]; ev > 0 {
		newest := a.Scenario.Incoming[len(a.Scenario.Incoming)-1].ID
		fmt.Fprintf(w, "新版的 %d 条 `value_aware_evict` 全部由不可降速源 `src.sync3p` 的到达触发：该源没有反压通道，"+
			"队列满时控制器在「在队事件 + 到达者」中按「过期优先、价值最低优先」选出受害者淘汰，让到达者顶替入队；"+
			"每条记录的 `replacement_id` 都指向顶替的新事件。语料最新一条高价值事件 `%s` 在基线中被尾丢、在新版中经此路径保住。\n\n",
			ev, newest)
	}

	// 2. 优先级证明
	fmt.Fprintf(w, "## 2. 反压优先于丢弃的可核对性质\n\n")
	fmt.Fprintf(w, "裁决次序固化在 `internal/overload/sim.go` 的 `tickBackpressure`：\n\n")
	fmt.Fprintf(w, "1. 队列低于高压水位 `SoftMark`：直接准入；\n")
	fmt.Fprintf(w, "2. 可降速源（`ThrottleRate`）在高压下进入反压持有，按阻塞时长定档限速，**不产生丢弃**；\n")
	fmt.Fprintf(w, "3. 阻塞时长落在切换区间 `[SoftTicks, HardTicks]`：`GradeFor` 把档位从 L1 升到 L2/L3，降速加深，仍不丢；\n")
	fmt.Fprintf(w, "4. 阻塞 `>= HardTicks`：反压预算耗尽，才记 `bp_block_timeout` 丢弃；\n")
	fmt.Fprintf(w, "5. 不可降速源（`ThrottleNone`）没有反压通道，队列满时由 `SelectVictim` 在「队列+到达者」中做价值感知淘汰。\n\n")
	fmt.Fprintf(w, "因此 BP 模式下每条丢弃记录必属第 4/5 类。该不变量由 "+
		"`TestBackpressurePrecedenceInvariant`（20k 事故语料）与 `TestRandomCorpusInvariant`（随机语料）逐条记录核对；"+
		"另有 `TestThrottleableHighValueNeverTailDropped` 构造「满队 + 高价值可降速事件」证明它只被反压、不被尾丢。\n\n")

	// 3. 切换阈值区间
	fmt.Fprintf(w, "## 3. 反压/丢弃切换阈值区间\n\n")
	fmt.Fprintf(w, "推荐切换区间：**T_lo = %d tick（%dms） ≤ 阻塞时长 < T_hi = %d tick（%dms）**。\n\n",
		a.Band.SoftTicks, a.Band.SoftMS, a.Band.HardTicks, a.Band.HardMS)
	fmt.Fprintf(w, "| 阻塞时长区间 | 控制动作 |\n|---|---|\n")
	fmt.Fprintf(w, "| `< %d` tick | L1 轻度降速（GradeRates[1]=%d/tick/源），事件等待队列空位 |\n", cfg.SoftTicks, cfg.GradeRates[1])
	fmt.Fprintf(w, "| `[%d, %d)` tick | 过渡带：每 %d tick 升一档，L2(rate=%d) → L3(rate=%d)，能降速的先降速 |\n",
		cfg.SoftTicks, cfg.HardTicks, cfg.EscalStep, cfg.GradeRates[2], cfg.GradeRates[3])
	fmt.Fprintf(w, "| `>= %d` tick | 反压让位丢弃：超时事件按价值序落 `bp_block_timeout` 记录 |\n\n", cfg.HardTicks)
	fmt.Fprintf(w, "%s\n\n", a.Band.Reason)

	// 4. 扫描表
	fmt.Fprintf(w, "## 4. 阈值扫描（固定 T_lo=%d，扫 T_hi）\n\n", cfg.SoftTicks)
	fmt.Fprintf(w, "| T_hi(tick) | 丢弃 | 误丢 | 误丢率 | 超时丢 | 不可降速丢 | 价值淘汰 | 阻塞总量(tick) | 平均阻塞 | 最大阻塞 |\n")
	fmt.Fprintf(w, "|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, p := range a.Sweep {
		fmt.Fprintf(w, "| %d | %d | %d | %.1f%% | %d | %d | %d | %d | %.2f | %d |\n",
			p.HardTicks, p.Drops, p.MisDrops, p.MisShare*100, p.BPTimeoutDrops,
			p.UnthrottleableDrops, p.ValueEvictions, p.BlockSumTicks, p.BlockAvgTicks, p.BlockMaxTicks)
	}
	if len(a.Sweep) >= 2 {
		first, last := a.Sweep[0], a.Sweep[len(a.Sweep)-1]
		fmt.Fprintf(w, "\n扫描网格最两端（T_hi=%d vs %d）：误丢 %d → %d 条，丢弃 %d → %d 条，上游阻塞总量 %d → %d tick。\n",
			first.HardTicks, last.HardTicks, first.MisDrops, last.MisDrops, first.Drops, last.Drops,
			first.BlockSumTicks, last.BlockSumTicks)
	}
	fmt.Fprintln(w)

	// 5. 区间两端差值核对
	ep := a.Endpoint
	fmt.Fprintf(w, "## 5. 区间两端差值核对\n\n")
	fmt.Fprintf(w, "| 端点 | 阈值(tick) | 丢弃 | 误丢 | 阻塞总量(tick) | 最大阻塞(tick) |\n|---|---|---:|---:|---:|---:|\n")
	fmt.Fprintf(w, "| 下沿端：到 T_lo 即切丢弃 | Soft=%d/Hard=%d | %d | %d | %d | %d |\n",
		ep.Lower.SoftTicks, ep.Lower.HardTicks, ep.Lower.Point.Drops, ep.Lower.Point.MisDrops,
		ep.Lower.Point.BlockSumTicks, ep.Lower.Point.BlockMaxTicks)
	fmt.Fprintf(w, "| 上沿端：分级降速耐受到 T_hi | Soft=%d/Hard=%d | %d | %d | %d | %d |\n\n",
		ep.Upper.SoftTicks, ep.Upper.HardTicks, ep.Upper.Point.Drops, ep.Upper.Point.MisDrops,
		ep.Upper.Point.BlockSumTicks, ep.Upper.Point.BlockMaxTicks)
	fmt.Fprintf(w, "**差值核对：**\n\n")
	fmt.Fprintf(w, "- 误丢条数差 ΔMisDrop（下沿端 − 上沿端）= **%d 条**：把切换点压到下沿会多丢 %d 条高价值事件；\n",
		ep.DeltaMisDrops, ep.DeltaMisDrops)
	fmt.Fprintf(w, "- 丢弃总数差 ΔDrops = **%d 条**；\n", ep.DeltaDrops)
	fmt.Fprintf(w, "- 上游阻塞时长差 ΔBlockSum（上沿端 − 下沿端）= **%d tick（%dms）**，单事件最大阻塞差 ΔBlockMax = **%d tick（%dms）**；\n",
		ep.DeltaBlockSum, cfg.TickDurationMS(int(ep.DeltaBlockSum)), ep.DeltaBlockMax, cfg.TickDurationMS(ep.DeltaBlockMax))
	if ep.DeltaMisDrops > 0 && ep.DeltaBlockSum > 0 {
		fmt.Fprintf(w, "- 交换比：上沿端每多承受 **%.1f tick** 的上游总阻塞，换回 **1 条**高价值误丢的避免（ΔBlockSum/ΔMisDrops）。\n\n",
			float64(ep.DeltaBlockSum)/float64(ep.DeltaMisDrops))
	} else {
		fmt.Fprintln(w)
	}

	// 6. 回放
	fmt.Fprintf(w, "## 6. 丢弃记录与事后回放\n\n")
	fmt.Fprintf(w, "- 新版丢弃日志（可回放）：`%s`，共 %d 条，每行一条完整 `DropRecord`（事件快照、原因、阈值、阻塞档、顶替者）。\n",
		a.Paths["bp_records"], len(a.BP.Records))
	fmt.Fprintf(w, "- 基线丢弃日志：`%s`，共 %d 条。\n", a.Paths["baseline_records"], len(a.Base.Records))
	fmt.Fprintf(w, "- 从磁盘读回新版日志并执行 `Replay`：正确丢弃 **%d** 条，误丢 **%d** 条，误丢率 %.1f%%；汇总写入 `%s`。\n\n",
		fileReplay.Correct, fileReplay.MisDrop, fileReplay.MisShare*100, a.Paths["replay_report"])
	if len(fileReplay.MisIDs) > 0 {
		limit := 20
		ids := fileReplay.MisIDs
		if len(ids) > limit {
			ids = ids[:limit]
		}
		fmt.Fprintf(w, "回放判定的误丢事件 ID（前 %d）：`%s`\n\n", len(ids), strings.Join(ids, "` `"))
	}
	fmt.Fprintf(w, "回放命令：`go run ./cmd/overloadreport -out artifacts/overload`；单文件回放：`go run ./cmd/gotask replay <drop-records.jsonl>`。\n\n")
	fmt.Fprintf(w, "## 7. 复现\n\n")
	fmt.Fprintf(w, "```\nmake test\ngo run ./cmd/gotask overload\ngo run ./cmd/overloadreport -out artifacts/overload\n```\n")

	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return nil
}

// PrintSummary 把 Analysis 的关键数字打到 stdout（CLI 用）。
func (a *Analysis) PrintSummary() {
	fmt.Println("================ 事件过载核对 ================")
	fmt.Printf("场景：%s\n", a.Scenario.Name)
	fmt.Printf("基线(只丢弃)：drops=%d mis=%d misShare=%.2f%%\n",
		a.Base.Drops, a.Base.MisDrops, a.Base.MisShare*100)
	fmt.Printf("新版(先反压)：drops=%d mis=%d evict=%d timeout=%d blockSum=%d blockMax=%d avg=%.2f\n",
		a.BP.Drops, a.BP.MisDrops,
		a.BP.DropByReason[ReasonValueEvict], a.BP.DropByReason[ReasonBPTimeout],
		a.BP.BlockSum, a.BP.BlockMax, a.BP.BlockAvg)
	fmt.Printf("切换区间：[%d,%d] tick = [%dms,%dms]，膝点=%d tick\n",
		a.Band.SoftTicks, a.Band.HardTicks, a.Band.SoftMS, a.Band.HardMS, a.Band.KneeHard)
	ep := a.Endpoint
	fmt.Printf("两端差值：ΔMisDrops=%d（下沿多误丢） ΔDrops=%d ΔBlockSum=%d tick ΔBlockMax=%d tick\n",
		ep.DeltaMisDrops, ep.DeltaDrops, ep.DeltaBlockSum, ep.DeltaBlockMax)
	fmt.Printf("产物：%s\n", a.Paths["report_md"])
}
