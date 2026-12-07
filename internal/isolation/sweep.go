package isolation

import (
	"sort"
)

// Grid 是扫描网格。窗口单位秒，JitterAdd 是在各表基础抖动上额外叠加的 ±幅度。
type Grid struct {
	FlowWindows    []int
	SummaryWindows []int
	JitterAdd      []int
	Seeds          []int64
}

// DefaultGrid 返回报告使用的中等规模网格。
func DefaultGrid() Grid {
	return Grid{
		FlowWindows:    []int{0, 300, 600, 900, 1200, 1500, 1800},
		SummaryWindows: []int{0, 600, 1200, 1800, 2400, 3000, 3600},
		JitterAdd:      []int{0, 120, 300, 600},
		Seeds:          []int64{11, 22, 33},
	}
}

// QuickGrid 返回测试与快速演示用的小网格。
func QuickGrid() Grid {
	return Grid{
		FlowWindows:    []int{0, 900, 1500},
		SummaryWindows: []int{0, 2400},
		JitterAdd:      []int{0, 600},
		Seeds:          []int64{1, 2},
	}
}

// Cell 是单个 (窗口, 抖动, 种子) 组合的结果。
type Cell struct {
	FlowWindow    int     `json:"flowWindowSec"`
	SummaryWindow int     `json:"summaryWindowSec"`
	JitterAddSec  int     `json:"jitterAddSec"`
	Seed          int64   `json:"seed"`
	Ratio         float64 `json:"ratio"`
	Overwritten   int     `json:"overwritten"`
	LiveTotal     int     `json:"liveTotal"`
	ElapsedSec    int     `json:"elapsedSec"`
}

// GridRow 是固定 (Wf,Ws,J) 下跨种子的聚合。
type GridRow struct {
	FlowWindow    int     `json:"flowWindowSec"`
	SummaryWindow int     `json:"summaryWindowSec"`
	JitterAddSec  int     `json:"jitterAddSec"`
	PeakRatio     float64 `json:"peakRatio"` // 跨种子峰值占比（抖动峰值用占比衡量）
	MeanRatio     float64 `json:"meanRatio"`
	PeakOverwrite int     `json:"peakOverwritten"`
	MaxElapsedSec int     `json:"maxElapsedSec"`
	Runs          int     `json:"runs"`
}

// WindowRow 是固定 (Wf,Ws) 下跨抖动与种子的聚合（窗口选择依据）。
type WindowRow struct {
	FlowWindow    int     `json:"flowWindowSec"`
	SummaryWindow int     `json:"summaryWindowSec"`
	PeakRatio     float64 `json:"peakRatio"`
	PeakOverwrite int     `json:"peakOverwritten"`
	MaxElapsedSec int     `json:"maxElapsedSec"`
	Zero          bool    `json:"zero"`
}

// JitterPoint 是固定窗口配置下，峰值占比随额外抖动变化的曲线点。
type JitterPoint struct {
	JitterAddSec          int     `json:"jitterAddSec"`
	UnisolatedPeakRatio   float64 `json:"unisolatedPeakRatio"`
	IsolatedPeakRatio     float64 `json:"isolatedPeakRatio"`
	UnisolatedPeakCount   int     `json:"unisolatedPeakOverwritten"`
	IsolatedPeakCount     int     `json:"isolatedPeakOverwritten"`
	IsolatedMaxElapsedSec int     `json:"isolatedMaxElapsedSec"`
}

// SweepResult 是扫描汇总。
type SweepResult struct {
	Grid        Grid          `json:"grid"`
	Rows        []GridRow     `json:"rows"`
	WindowGrid  []WindowRow   `json:"windowGrid"`
	JitterCurve []JitterPoint `json:"jitterCurve"`
	// RecommendedFlow / RecommendedSummary 是在整个扫描 envelope（含最大抖动、全部种子）
	// 下把峰值占比压到 0 的最小分级窗口。
	RecommendedFlow    int `json:"recommendedFlowWindowSec"`
	RecommendedSummary int `json:"recommendedSummaryWindowSec"`
}

// Sweep 在 base 场景上扫描窗口网格；每个组合用按表级窗口构造的配置跑完整隔离模式。
func Sweep(base Params, g Grid) *SweepResult {
	sr := &SweepResult{Grid: g}
	type aggKey struct{ wf, ws, j int }
	agg := map[aggKey]*GridRow{}
	var cells []Cell

	for _, wf := range g.FlowWindows {
		for _, ws := range g.SummaryWindows {
			cfg := tierConfig(base.Tables, wf, ws)
			for _, ja := range g.JitterAdd {
				for _, seed := range g.Seeds {
					p := base
					p.Seed = seed
					p.Mode = ModeIsolated
					ts := append([]TableSpec(nil), base.Tables...)
					for i := range ts {
						ts[i].JitterAddSec = ja
					}
					p.Tables = ts
					res, err := Run(p, cfg)
					if err != nil {
						panic(err) // 参数来自内置网格，不应失败
					}
					c := Cell{
						FlowWindow: wf, SummaryWindow: ws, JitterAddSec: ja, Seed: seed,
						Ratio: res.OverwriteRatio, Overwritten: res.Overwritten,
						LiveTotal: res.LiveTotal, ElapsedSec: res.ElapsedSec,
					}
					cells = append(cells, c)
					k := aggKey{wf, ws, ja}
					row := agg[k]
					if row == nil {
						row = &GridRow{FlowWindow: wf, SummaryWindow: ws, JitterAddSec: ja}
						agg[k] = row
					}
					row.Runs++
					row.MeanRatio += c.Ratio
					if c.Ratio > row.PeakRatio {
						row.PeakRatio = c.Ratio
					}
					if c.Overwritten > row.PeakOverwrite {
						row.PeakOverwrite = c.Overwritten
					}
					if c.ElapsedSec > row.MaxElapsedSec {
						row.MaxElapsedSec = c.ElapsedSec
					}
				}
			}
		}
	}
	// 汇总 GridRow（MeanRatio 求均值）并按网格顺序排序。
	rows := make([]GridRow, 0, len(agg))
	for _, r := range agg {
		if r.Runs > 0 {
			r.MeanRatio /= float64(r.Runs)
		}
		rows = append(rows, *r)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].FlowWindow != rows[j].FlowWindow {
			return rows[i].FlowWindow < rows[j].FlowWindow
		}
		if rows[i].SummaryWindow != rows[j].SummaryWindow {
			return rows[i].SummaryWindow < rows[j].SummaryWindow
		}
		return rows[i].JitterAddSec < rows[j].JitterAddSec
	})
	sr.Rows = rows

	// WindowGrid：跨 JitterAdd 与种子取峰值。
	wagg := map[[2]int]*WindowRow{}
	for _, c := range cells {
		k := [2]int{c.FlowWindow, c.SummaryWindow}
		w := wagg[k]
		if w == nil {
			w = &WindowRow{FlowWindow: c.FlowWindow, SummaryWindow: c.SummaryWindow}
			wagg[k] = w
		}
		if c.Ratio > w.PeakRatio {
			w.PeakRatio = c.Ratio
		}
		if c.Overwritten > w.PeakOverwrite {
			w.PeakOverwrite = c.Overwritten
		}
		if c.ElapsedSec > w.MaxElapsedSec {
			w.MaxElapsedSec = c.ElapsedSec
		}
	}
	wrows := make([]WindowRow, 0, len(wagg))
	for _, w := range wagg {
		w.Zero = w.PeakOverwrite == 0
		wrows = append(wrows, *w)
	}
	sort.Slice(wrows, func(i, j int) bool {
		if wrows[i].FlowWindow != wrows[j].FlowWindow {
			return wrows[i].FlowWindow < wrows[j].FlowWindow
		}
		return wrows[i].SummaryWindow < wrows[j].SummaryWindow
	})
	sr.WindowGrid = wrows

	// 推荐窗口：各自取能在全 envelope 归零的最小窗口。
	sr.RecommendedFlow = minZeroWindow(wrows, true)
	sr.RecommendedSummary = minZeroWindow(wrows, false)

	// 抖动曲线：在推荐窗口配置下，随额外抖动的峰值占比（隔离 vs 不隔离）。
	sr.JitterCurve = buildJitterCurve(base, g, sr.RecommendedFlow, sr.RecommendedSummary)
	return sr
}

// tierConfig 用统一的分级窗口构造按表名配置（每张表都有显式策略）。
func tierConfig(tables []TableSpec, wf, ws int) *Config {
	pols := make([]Policy, 0, len(tables))
	for _, t := range tables {
		w := wf
		if t.Tier == TierSummary {
			w = ws
		}
		pols = append(pols, Policy{
			Table: t.Name, Tier: t.Tier, WindowSec: w,
			Queue: true, GateHoldSec: w, DrainRatePerSec: 200,
		})
	}
	cfg, err := NewConfig(pols, Policy{Table: "*", Tier: TierFlow, WindowSec: wf, Queue: true, GateHoldSec: wf})
	if err != nil {
		panic(err)
	}
	return cfg
}

// RecommendedConfig 用扫描推荐的分级窗口构造生产配置（保留各表名显式条目）。
func RecommendedConfig(tables []TableSpec, wf, ws int) *Config {
	return tierConfig(tables, wf, ws)
}

func minZeroWindow(rows []WindowRow, flow bool) int {
	best := -1
	for _, r := range rows {
		if !r.Zero {
			continue
		}
		w := r.SummaryWindow
		if flow {
			w = r.FlowWindow
		}
		if best == -1 || w < best {
			best = w
		}
	}
	if best == -1 {
		// 网格内没有归零组合：返回网格最大窗口，提示需要扩大网格/窗口。
		for _, r := range rows {
			w := r.SummaryWindow
			if flow {
				w = r.FlowWindow
			}
			if w > best {
				best = w
			}
		}
	}
	return best
}

func buildJitterCurve(base Params, g Grid, wf, ws int) []JitterPoint {
	cfg := tierConfig(base.Tables, wf, ws)
	seeds := g.Seeds
	if len(seeds) == 0 {
		seeds = []int64{1}
	}
	out := make([]JitterPoint, 0, len(g.JitterAdd))
	for _, ja := range g.JitterAdd {
		jp := JitterPoint{JitterAddSec: ja}
		for _, seed := range seeds {
			ts := append([]TableSpec(nil), base.Tables...)
			for i := range ts {
				ts[i].JitterAddSec = ja
			}
			p := base
			p.Seed = seed
			p.Tables = ts

			p.Mode = ModeUnisolated
			r0, err := Run(p, DefaultConfig())
			if err != nil {
				panic(err)
			}
			if r0.OverwriteRatio > jp.UnisolatedPeakRatio {
				jp.UnisolatedPeakRatio = r0.OverwriteRatio
			}
			if r0.Overwritten > jp.UnisolatedPeakCount {
				jp.UnisolatedPeakCount = r0.Overwritten
			}

			p.Mode = ModeIsolated
			r1, err := Run(p, cfg)
			if err != nil {
				panic(err)
			}
			if r1.OverwriteRatio > jp.IsolatedPeakRatio {
				jp.IsolatedPeakRatio = r1.OverwriteRatio
			}
			if r1.Overwritten > jp.IsolatedPeakCount {
				jp.IsolatedPeakCount = r1.Overwritten
			}
			if r1.ElapsedSec > jp.IsolatedMaxElapsedSec {
				jp.IsolatedMaxElapsedSec = r1.ElapsedSec
			}
		}
		out = append(out, jp)
	}
	return out
}
