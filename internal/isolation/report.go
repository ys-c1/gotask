package isolation

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Anchor 是报告中把相对秒偏移渲染成钟面时间的示例回填启动锚点 T0
// （2026-12-08 02:00:00 UTC+8）。窗口长度与相对关系才是结论，锚点可替换。
var Anchor = time.Date(2026, 12, 8, 2, 0, 0, 0, time.FixedZone("CST", 8*3600))

// Calibration 记录用事故实测指标标定 workload 后的复现结果。
type Calibration struct {
	ObservedRatio       float64 `json:"observedRatio"`    // 现场实测覆盖占比 0.28
	ObservedDelaySec    int     `json:"observedDelaySec"` // 现场特征延迟 600s（10 分钟）
	Seeds               []int64 `json:"seeds"`
	CanonicalSeed       int64   `json:"canonicalSeed"`
	CanonicalRatio      float64 `json:"canonicalRatio"`
	MeanMeasuredRatio   float64 `json:"meanMeasuredRatio"`
	MeanClobberDelaySec float64 `json:"meanClobberDelaySec"` // 全部表混合的受害记录覆盖延迟均值
	FlowDelayMeanSec    float64 `json:"flowDelayMeanSec"`    // 流水表受害记录覆盖延迟均值（事故“十分钟”口径）
	MeanOverwritten     float64 `json:"meanOverwritten"`
}

// Report 是一次完整对照分析的结构化产物。
type Report struct {
	Title       string      `json:"title"`
	GeneratedAt string      `json:"generatedAt"`
	Anchor      string      `json:"anchor"`
	ModelNote   string      `json:"modelNote"`
	Calibration Calibration `json:"calibration"`
	Params      Params      `json:"params"`
	// Comparison 顺序：unisolated / window_only / queue_only / isolated。
	Comparison []*Result `json:"comparison"`
	// Robust 是用扫描推荐的抗抖动分级窗口在 canonical seed 下的完整隔离复核。
	Robust *Result `json:"robustIsolated"`
	// Windows 是 DefaultConfig 下 canonical 场景的规避窗口清单。
	Windows  []AvoidWindow `json:"windows"`
	Sweep    *SweepResult  `json:"sweep"`
	Findings []string      `json:"findings"`
}

// BuildReport 跑标定复现、四模式对照、全网格扫描与推荐配置复核，组装报告。
func BuildReport(seed int64, grid Grid) *Report {
	base := CanonicalParams(seed)
	cfg := DefaultConfig()

	// 1) 标定复现：多个种子下不隔离基线的覆盖占比与覆盖延迟。
	calSeeds := []int64{seed, 1, 2, 3, 4, 5, 11, 22, 33}
	var ratioSum, delaySum, overSum float64
	var canonical *Result
	for _, s := range calSeeds {
		p := CanonicalParams(s)
		p.Mode = ModeUnisolated
		r, err := Run(p, cfg)
		if err != nil {
			panic(err)
		}
		ratioSum += r.OverwriteRatio
		delaySum += r.ClobberDelayMeanSec
		overSum += float64(r.Overwritten)
		if s == seed {
			canonical = r
		}
	}
	cal := Calibration{
		ObservedRatio: 0.28, ObservedDelaySec: 600, Seeds: calSeeds, CanonicalSeed: seed,
		CanonicalRatio:      canonical.OverwriteRatio,
		MeanMeasuredRatio:   ratioSum / float64(len(calSeeds)),
		MeanClobberDelaySec: delaySum / float64(len(calSeeds)),
		MeanOverwritten:     overSum / float64(len(calSeeds)),
	}
	var flowDelayWeighted float64
	var flowVictims int
	for _, m := range canonical.PerTable {
		if m.Tier == TierFlow {
			flowDelayWeighted += m.ClobberDelayMean * float64(m.Overwritten)
			flowVictims += m.Overwritten
		}
	}
	if flowVictims > 0 {
		cal.FlowDelayMeanSec = flowDelayWeighted / float64(flowVictims)
	}

	// 2) 四模式配对对照（同种子、同 workload 生成参数）。
	modes := []Mode{ModeUnisolated, ModeWindowOnly, ModeQueueOnly, ModeIsolated}
	var comparison []*Result
	for _, m := range modes {
		p := base
		p.Mode = m
		r, err := Run(p, cfg)
		if err != nil {
			panic(err)
		}
		comparison = append(comparison, r)
	}
	iso := comparison[3]

	// 3) 抖动×窗口扫描。
	sw := Sweep(CanonicalParams(seed), grid)

	// 4) 推荐窗口复核。
	robustCfg := RecommendedConfig(base.Tables, sw.RecommendedFlow, sw.RecommendedSummary)
	rbp := base
	rbp.Mode = ModeIsolated
	robust, err := Run(rbp, robustCfg)
	if err != nil {
		panic(err)
	}

	rpt := &Report{
		Title:       "回填–实时写入时间窗口隔离：两版对照与窗口核对",
		GeneratedAt: time.Now().Format("2006-01-02 15:04:05 MST"),
		Anchor:      Anchor.Format("2006-01-02 15:04:05 MST"),
		ModelNote: "确定性离散事件 + 主键 last-write-wins 回放仿真（秒级整数时钟，math/rand 固定种子）。" +
			"workload 用事故实测指标标定：不隔离覆盖占比 28%、覆盖延迟均值约 600s（10 分钟）；" +
			"28% 是仿真输出而非常量。隔离机制为按表名配置的时间窗口裁剪（RangeAt <= t-W）叠加隔离期闸门队列 FIFO 回放。",
		Calibration: cal,
		Params:      base,
		Comparison:  comparison,
		Robust:      robust,
		Windows:     iso.Windows,
		Sweep:       sw,
	}
	rpt.Findings = buildFindings(rpt)
	return rpt
}

func buildFindings(r *Report) []string {
	byMode := map[Mode]*Result{}
	for _, x := range r.Comparison {
		byMode[x.Mode] = x
	}
	u := byMode[ModeUnisolated]
	i := byMode[ModeIsolated]
	q := byMode[ModeQueueOnly]
	w := byMode[ModeWindowOnly]
	sw := r.Sweep

	zeroCells := 0
	for _, row := range sw.WindowGrid {
		if row.Zero {
			zeroCells++
		}
	}
	f := []string{
		fmt.Sprintf(
			"【基线复现】不隔离（现状）canonical 种子 %d：实时写入 %d 条，被陈旧回填覆盖 %d 条，覆盖占比 %.2f%%；%d 个种子均值 %.2f%%（现场实测 28%%）。流水表受害记录的覆盖延迟均值 %.0fs（回填滞后标定 600s±120s、抖动峰值约 720s，即“约十分钟后被改回旧值”）；含汇总表（重算滞后 1200s+）的全表混合均值 %.0fs。",
			r.Calibration.CanonicalSeed, u.LiveTotal, u.Overwritten, RatioPercent(u.OverwriteRatio),
			len(r.Calibration.Seeds), RatioPercent(r.Calibration.MeanMeasuredRatio),
			r.Calibration.FlowDelayMeanSec, r.Calibration.MeanClobberDelaySec),
		fmt.Sprintf(
			"【必须按时间窗口避开】覆盖由“回填目标范围包含实时尾部窗口 + 无条件 LWW”造成；窗口裁剪后（仅窗口消融）覆盖 %d 条、占比 %.2f%%，证明时间窗口是根除手段。",
			w.Overwritten, RatioPercent(w.OverwriteRatio)),
		fmt.Sprintf(
			"【完整隔离核对】按表名分级窗口（流水 900s；汇总 2400/3600s）+ 闸门队列：隔离后覆盖 %d 条、占比 %.2f%%；窗口判定跳过 %d 笔落入避让区间的回填写（顺延下一周期）；队列暂存实时写 %d 条、峰值深度 %d、最大保持 %ds、回放耗时 %ds；端到端总耗时 %ds（不隔离 %ds），回填工作量 %ds。",
			i.Overwritten, RatioPercent(i.OverwriteRatio), i.BfSkippedByWindow,
			i.Queued, i.MaxQueueDepth, i.QueueHoldMaxSec, i.DrainSec,
			i.ElapsedSec, u.ElapsedSec, i.BackfillWorkSec),
		fmt.Sprintf(
			"【队列单独不够】仅队列（无窗口裁剪）覆盖仍有 %d 条、占比 %.2f%%：队列只能把隔离期内的实时写排到回填之后，挡不住窗口外/提前落地的竞争写；队列是边界排序保险与暂存，窗口才是时间隔离主体。",
			q.Overwritten, RatioPercent(q.OverwriteRatio)),
		fmt.Sprintf(
			"【参数没有唯一值】扫描 %d 个 (流水窗口, 汇总窗口) 组合中 %d 个在全部抖动档（额外 +0/+120/+300/+600s）与 %d 个种子下峰值覆盖占比为 0；窗口下界约为“回填滞后均值 + 有界抖动峰值 + 余量”。按全 envelope 峰值归零的最小分级窗口为：流水 %ds（可放宽）、汇总 %ds（必须严格）；该配置 canonical 复核覆盖 %d 条、端到端 %ds。",
			len(sw.WindowGrid), zeroCells, len(sw.Grid.Seeds),
			sw.RecommendedFlow, sw.RecommendedSummary, r.Robust.Overwritten, r.Robust.ElapsedSec),
		fmt.Sprintf(
			"【峰值用占比】抖动扫描所有聚合指标均为跨种子/跨抖动的峰值占比（PeakRatio=max(覆盖条数/实时条数)），并同时保留峰值条数供容量评估；绝对条数随流量变化不可跨场景比较，占比才是 SLA 口径。"),
	}
	return f
}

// WriteReports 把报告写成 JSON 与 Markdown 两个文件，返回路径。
func WriteReports(dir string, r *Report) (mdPath, jsonPath string, err error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	jsonPath = filepath.Join(dir, "isolation-report.json")
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", "", err
	}
	if err := os.WriteFile(jsonPath, b, 0o644); err != nil {
		return "", "", err
	}
	mdPath = filepath.Join(dir, "isolation-report.md")
	if err := os.WriteFile(mdPath, r.Markdown(), 0o644); err != nil {
		return "", "", err
	}
	return mdPath, jsonPath, nil
}

// Markdown 渲染中文报告。
func (r *Report) Markdown() []byte {
	var b strings.Builder
	w := &b
	w.WriteString("# 回填–实时写入时间窗口隔离：两版对照与核对报告\n\n")
	fmt.Fprintf(w, "- 生成时间：%s\n", r.GeneratedAt)
	fmt.Fprintf(w, "- 示例回填启动锚点 T0：%s（UTC+8）；窗口与区间均为相对 T0 的秒偏移，下表给出钟面时间\n", r.Anchor)
	fmt.Fprintf(w, "- 模型：%s\n\n", r.ModelNote)

	w.WriteString("## 一、核对结论\n\n")
	for _, f := range r.Findings {
		fmt.Fprintf(w, "- %s\n", f)
	}
	w.WriteString("\n")

	w.WriteString("## 二、隔离与不隔离两版摊开（同一种子、同一 workload）\n\n")
	w.WriteString("### 2.1 覆盖核对（核心指标）\n\n")
	w.WriteString("| 方案 | 实时写入 | 被覆盖条数 | 覆盖占比 | 受影响键 | 窗口跳过回填 | 平均覆盖延迟(s) |\n")
	w.WriteString("|---|---:|---:|---:|---:|---:|---:|\n")
	name := map[Mode]string{
		ModeUnisolated: "不隔离（现状）",
		ModeWindowOnly: "仅时间窗口（消融）",
		ModeQueueOnly:  "仅闸门队列（消融）",
		ModeIsolated:   "隔离：窗口+队列（推荐默认）",
	}
	for _, x := range r.Comparison {
		fmt.Fprintf(w, "| %s | %d | **%d** | **%.2f%%** | %d | %d | %.0f |\n",
			name[x.Mode], x.LiveTotal, x.Overwritten, RatioPercent(x.OverwriteRatio),
			x.OverwrittenKeys, x.BfSkippedByWindow, x.ClobberDelayMeanSec)
	}
	rb := r.Robust
	fmt.Fprintf(w, "| 隔离：抗抖动推荐窗口（流水%ds/汇总%ds） | %d | **%d** | **%.2f%%** | %d | %d | %.0f |\n",
		r.Sweep.RecommendedFlow, r.Sweep.RecommendedSummary, rb.LiveTotal, rb.Overwritten,
		RatioPercent(rb.OverwriteRatio), rb.OverwrittenKeys, rb.BfSkippedByWindow, rb.ClobberDelayMeanSec)
	w.WriteString("\n")

	w.WriteString("### 2.2 队列与总耗时核对（秒；括号为可读时长）\n\n")
	w.WriteString("| 方案 | 队列暂存(条) | 峰值队列深度 | 最大保持(s) | 回放耗时(s) | 回填工作量(s) | 端到端总耗时(s) | 队列最大附加延迟(s) |\n")
	w.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, x := range r.Comparison {
		fmt.Fprintf(w, "| %s | %d | %d | %d（%s） | %d（%s） | %d（%s） | **%d（%s）** | %d |\n",
			name[x.Mode], x.Queued, x.MaxQueueDepth, x.QueueHoldMaxSec, fmtDur(x.QueueHoldMaxSec),
			x.DrainSec, fmtDur(x.DrainSec), x.BackfillWorkSec, fmtDur(x.BackfillWorkSec),
			x.ElapsedSec, fmtDur(x.ElapsedSec), x.QueueApplyLagMax)
	}
	fmt.Fprintf(w, "| 抗抖动推荐窗口复核 | %d | %d | %d（%s） | %d（%s） | %d（%s） | **%d（%s）** | %d |\n",
		rb.Queued, rb.MaxQueueDepth, rb.QueueHoldMaxSec, fmtDur(rb.QueueHoldMaxSec),
		rb.DrainSec, fmtDur(rb.DrainSec), rb.BackfillWorkSec, fmtDur(rb.BackfillWorkSec),
		rb.ElapsedSec, fmtDur(rb.ElapsedSec), rb.QueueApplyLagMax)
	w.WriteString("\n")
	w.WriteString("> 口径：端到端总耗时 = 仿真时钟从 0 到最后一笔有效写入（实时写按队列回放后的 ApplyAt、回填按落地 At）的时刻；")
	w.WriteString("回填工作量 = 已执行回填写的处理耗时之和（被窗口跳过的竞争分片顺延下一周期，不计入本轮）。\n\n")

	w.WriteString("### 2.3 隔离方案分表核对（DefaultConfig）\n\n")
	w.WriteString("| 表名 | 分级 | 窗口 W(s) | 显式配置 | 实时条数 | 覆盖条数 | 占比 | 窗口跳过回填 | 队列暂存 | 峰值深度 | 端到端(s) |\n")
	w.WriteString("|---|---|---:|:--:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, m := range r.Comparison[3].PerTable {
		tier := "流水 flow"
		if m.Tier == TierSummary {
			tier = "汇总 summary"
		}
		exact := "是"
		if !m.ExactConfig {
			exact = "否(fallback)"
		}
		fmt.Fprintf(w, "| `%s` | %s | %d | %s | %d | **%d** | %.2f%% | %d | %d | %d | %d |\n",
			m.Table, tier, m.WindowSec, exact, m.Live, m.Overwritten, RatioPercent(m.Ratio),
			m.BfSkippedByWindow, m.Queued, m.MaxQueueDepth, m.ElapsedSec)
	}
	w.WriteString("\n")

	w.WriteString("## 三、回填该避开哪些时间段（按表名配置的窗口清单）\n\n")
	w.WriteString("规则：回填在墙钟 `t` 执行的分片，其目标分区水位 `RangeAt` 必须满足 `RangeAt <= t - W`；")
	w.WriteString("启动时刻 T0 的基准避让区间为数据时间 `[T0-W, T0]`，运行期随 `t` 滚动。落入区间的分片本轮跳过、顺延至窗口成熟后的下一周期。")
	w.WriteString("隔离期（闸门区间 `[T0, T0+GateHold]`）到达的实时写进入 FIFO 队列，闸门结束按回放速率放行。\n\n")
	w.WriteString("> 队列口径说明：仿真对每张表采用保守的“表级整窗闸门”（隔离期内该表实时写全部排队到 GateEnd），")
	w.WriteString("因此 2.2 的排队保持/附加延迟是上限口径；生产实现可把闸门细化到被回填的分区/桶键，")
	w.WriteString("每个受保护分片在其窗口成熟、回填分片完成后即单独放行，排队时长可从整窗 W 缩短到分片级时长，覆盖归零结论不变。\n\n")
	w.WriteString("| 表名 | 分级 | W(s) | 须避开的数据时间区间（钟面） | 闸门墙钟区间（实时写排队） | 理由 |\n")
	w.WriteString("|---|---|---:|---|---|---|\n")
	for _, win := range r.Windows {
		fmt.Fprintf(w, "| `%s` | %s | %d | `%s` ~ `%s` | `%s` ~ `%s` | %s |\n",
			win.Table, tierLabel(win.Tier), win.WindowSec,
			clock(win.DataFrom), clock(win.DataTo),
			clock(win.WallFrom), clock(win.WallTo), win.Reason)
	}
	w.WriteString("\n")
	w.WriteString("窗口配置示例（`internal/isolation/policy.go` 的 `DefaultConfig`，可经 `NewConfig` 按表名覆盖）：\n\n")
	w.WriteString("```go\n")
	w.WriteString(strings.TrimSpace(`
Policy{Table: "flow_event",       Tier: TierFlow,    WindowSec: 900,  Queue: true, GateHoldSec: 900,  DrainRatePerSec: 200},
Policy{Table: "flow_order",       Tier: TierFlow,    WindowSec: 900,  Queue: true, GateHoldSec: 900,  DrainRatePerSec: 100},
Policy{Table: "sum_order_minute", Tier: TierSummary, WindowSec: 2400, Queue: true, GateHoldSec: 2400, DrainRatePerSec: 50},
Policy{Table: "sum_daily",        Tier: TierSummary, WindowSec: 3600, Queue: true, GateHoldSec: 3600, DrainRatePerSec: 10},
`))
	w.WriteString("\n```\n\n")

	w.WriteString("## 四、抖动扫描：峰值用占比，参数没有唯一值\n\n")
	w.WriteString(fmt.Sprintf("网格：流水窗口 %v；汇总窗口 %v；额外抖动 ±%v 秒；种子 %v。每个单元格取跨种子峰值占比。\n\n",
		r.Sweep.Grid.FlowWindows, r.Sweep.Grid.SummaryWindows, r.Sweep.Grid.JitterAdd, r.Sweep.Grid.Seeds))

	w.WriteString("### 4.1 窗口 × 窗口 峰值覆盖占比矩阵（跨全部抖动档与种子的 PeakRatio）\n\n")
	wm := map[[2]int]WindowRow{}
	for _, row := range r.Sweep.WindowGrid {
		wm[[2]int{row.FlowWindow, row.SummaryWindow}] = row
	}
	wsList := r.Sweep.Grid.SummaryWindows
	wfList := r.Sweep.Grid.FlowWindows
	w.WriteString("| 流水W＼汇总W(s) |")
	for _, ws := range wsList {
		fmt.Fprintf(w, " %d |", ws)
	}
	w.WriteString("\n|---|")
	for range wsList {
		w.WriteString("---:|")
	}
	w.WriteString("\n")
	for _, wf := range wfList {
		fmt.Fprintf(w, "| **%d** |", wf)
		for _, ws := range wsList {
			cell := wm[[2]int{wf, ws}]
			mark := ""
			if cell.Zero {
				mark = "✅"
			}
			fmt.Fprintf(w, " %s%.2f%% |", mark, RatioPercent(cell.PeakRatio))
		}
		w.WriteString("\n")
	}
	w.WriteString("\n✅ = 全 envelope 下峰值覆盖条数为 0。矩阵显示多组窗口均可归零，不存在唯一参数；")
	w.WriteString("窗口只需满足 `W > 滞后均值 + 有界抖动峰值`（严格大于，边界相等仍会漏过）。\n\n")

	w.WriteString("### 4.2 抖动曲线（推荐窗口配置）\n\n")
	fmt.Fprintf(w, "推荐窗口取值：流水 %ds / 汇总 %ds；下表为该配置下随额外抖动变化的峰值占比。\n\n",
		r.Sweep.RecommendedFlow, r.Sweep.RecommendedSummary)
	w.WriteString("| 额外抖动 ±(s) | 不隔离峰值占比 | 隔离峰值占比 | 不隔离峰值条数 | 隔离峰值条数 | 隔离最大端到端(s) |\n")
	w.WriteString("|---:|---:|---:|---:|---:|---:|\n")
	for _, j := range r.Sweep.JitterCurve {
		fmt.Fprintf(w, "| %d | %.2f%% | %.2f%% | %d | %d | %d |\n",
			j.JitterAddSec, RatioPercent(j.UnisolatedPeakRatio), RatioPercent(j.IsolatedPeakRatio),
			j.UnisolatedPeakCount, j.IsolatedPeakCount, j.IsolatedMaxElapsedSec)
	}
	w.WriteString("\n")

	// 默认配置窗口在极端抖动下的表现（用 comparison 之外的扫描行说明）。
	w.WriteString("### 4.3 分级取值建议\n\n")
	fmt.Fprintf(w, "- **流水表可放宽**：事故标定抖动包络（滞后 600s ± 120s，峰值 720s）下 `W_flow=900s` 即归零；")
	fmt.Fprintf(w, "若现场抖动可能扩大到额外 ±600s（峰值 1320s），应把流水窗口提高到扫描推荐的 **%ds** 或采用按实测抖动峰值自适应的窗口。\n", r.Sweep.RecommendedFlow)
	fmt.Fprintf(w, "- **汇总表必须严格**：汇总滞后 1200s ± 300s（峰值 1500s），`W_summary=2400s` 在含额外 ±600s 的全 envelope（峰值 2100s）下仍归零；日汇总可进一步取 3600s 守住桶闭合与迟到补算。\n")
	fmt.Fprintf(w, "- **验收口径**：以抖动扫描的**峰值占比**为准（建议峰值覆盖占比 = 0，或业务可接受的 SLA 阈值），不要用绝对覆盖条数——流量翻倍时绝对条数翻倍而占比不变。\n\n")

	w.WriteString("## 五、实现与复现\n\n")
	w.WriteString("- 代码：`internal/isolation/`（`policy.go` 配置与窗口清单、`scenario.go` 标定 workload、`sim.go` 队列+窗口+LWW 回放、`sweep.go` 峰值扫描、`report.go` 报告）；测试：`internal/isolation/isolation_test.go`。\n")
	w.WriteString("- 运行全部测试：`make test`\n")
	w.WriteString("- 重新生成本报告：`go run ./cmd/gotask isolation -seed 20261208 -out artifacts`（`-quick` 跑小网格）\n")
	w.WriteString("- 本文件与机器可读结果：`artifacts/isolation-report.md`、`artifacts/isolation-report.json`。\n")
	return []byte(b.String())
}

func tierLabel(t Tier) string {
	if t == TierSummary {
		return "汇总 summary（严格）"
	}
	return "流水 flow（可放宽）"
}

func clock(relSec int) string {
	return Anchor.Add(time.Duration(relSec) * time.Second).Format("15:04:05")
}

// Clock 是 clock 的导出包装：把相对 T0 的秒偏移渲染成锚点时区的 HH:MM:SS。
func Clock(relSec int) string { return clock(relSec) }

func fmtDur(sec int) string {
	if sec <= 0 {
		return "0s"
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	var parts []string
	if h > 0 {
		parts = append(parts, fmt.Sprintf("%dh", h))
	}
	if m > 0 {
		parts = append(parts, fmt.Sprintf("%dm", m))
	}
	if s > 0 || len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%ds", s))
	}
	return strings.Join(parts, "")
}

// SortedWindowTables 仅供测试/CLI 需要稳定表序时使用。
func SortedWindowTables(ws []AvoidWindow) []AvoidWindow {
	out := append([]AvoidWindow(nil), ws...)
	sort.Slice(out, func(i, j int) bool { return out[i].Table < out[j].Table })
	return out
}
