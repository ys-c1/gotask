package backfill

import (
	"fmt"

	"gotask/internal/model"
	"gotask/internal/schedule"
)

// 标定口径（与看板四行对齐）：
//
//   - 补跑轮次平均七次：标定停机 6 小时、调度周期 50 分钟，错过轮次
//     floor(21600/3000)=7；
//   - 任务堆积时长峰值四十分钟：下游 3 条并行通道、每轮占一条通道
//     800s=13m20s，7 轮排成 ceil(7/3)=3 波，最老一轮等 3×800s=2400s=40min；
//   - 下游被打满两次：每个波次内 3 条通道同时有轮次在跑（3/3），
//     最后不完整的一波（1 轮）不算打满，整场共 ceil(7/3)-1=2 次；
//   - 停机六小时后队列重来、全量补齐：即“上限=0（不限）”的现状策略。
//
// 全量补齐与只补最后一轮的对照：40min 对 13m20s，正好三倍。
const (
	// CycleSec 标定调度周期：50 分钟。
	CycleSec = 50 * 60
	// Lanes 下游并行通道数。
	Lanes = 3
	// RoundServiceSec 一个补跑轮次占用一条下游通道的时长：13m20s。
	RoundServiceSec = 13*60 + 20
	// DesignOutageSec 标定停机时长：6 小时。
	DesignOutageSec = 6 * 60 * 60
	// DaySec 业务日长度（与 backfill.DayLength 同值，保留短名便于调用）。
	DaySec = DayLength
)

// 预算与目标（区间推导用）。
const (
	// MissingBudget 标定停机场景下允许放弃的轮次上限：2 轮（100 分钟）。
	// 这是数据完整性（下限）约束：设计场景 7 轮里至少补 5 轮，完整度≥71.4%。
	MissingBudget = 2
	// PeakBudgetSec 峰值堆积时长上限：40 分钟（不超过看板现状峰值）。
	PeakBudgetSec = 40 * 60
	// SaturationBudget 下游被打满次数上限：2 次（不超过看板现状）。
	SaturationBudget = 2
)

// BatchMetrics 是单个业务日批次的下游压力与完整性指标。
type BatchMetrics struct {
	Missed       int     // 该业务日错过轮次
	Backfill     int     // 实际补跑轮次（上限截断后）
	Missing      int     // 因上限放弃的轮次
	Waves        int     // 下游需要排几波：ceil(Backfill/Lanes)
	PeakSec      int     // 最老一轮的等待（=Waves*RoundServiceSec）
	Saturated    int     // 全通道打满的波数：floor(Backfill/Lanes)
	Completeness float64 // Backfill/Missed
}

// MeasureBatch 按给定上限计算单个业务日批次的指标；cap<=0 表示不限。
func MeasureBatch(missed, cap int) BatchMetrics {
	if missed < 0 {
		missed = 0
	}
	k := missed
	if cap > 0 && k > cap {
		k = cap
	}
	m := BatchMetrics{Missed: missed, Backfill: k, Missing: missed - k}
	m.Waves = (k + Lanes - 1) / Lanes
	m.PeakSec = m.Waves * RoundServiceSec
	m.Saturated = k / Lanes
	if missed > 0 {
		m.Completeness = float64(k) / float64(missed)
	} else {
		m.Completeness = 1
	}
	return m
}

// RangeConfig 是补跑上限区间的推导参数。
type RangeConfig struct {
	Cycle            int // 调度周期（秒）
	Lanes            int // 下游并行通道
	ServiceSec       int // 每轮占用一条通道的时长
	DesignOutageSec  int // 设计停机时长
	MissingBudget    int // 设计场景允许放弃的轮次
	PeakBudgetSec    int // 峰值堆积时长上限
	SaturationBudget int // 全通道打满次数上限
}

// DefaultRangeConfig 返回标定参数。
func DefaultRangeConfig() RangeConfig {
	return RangeConfig{
		Cycle:            CycleSec,
		Lanes:            Lanes,
		ServiceSec:       RoundServiceSec,
		DesignOutageSec:  DesignOutageSec,
		MissingBudget:    MissingBudget,
		PeakBudgetSec:    PeakBudgetSec,
		SaturationBudget: SaturationBudget,
	}
}

// Validate 检查参数。
func (c RangeConfig) Validate() error {
	if c.Cycle <= 0 || c.Lanes <= 0 || c.ServiceSec <= 0 ||
		c.DesignOutageSec <= 0 || c.MissingBudget < 0 ||
		c.PeakBudgetSec <= 0 || c.SaturationBudget < 0 {
		return fmt.Errorf("%w: 补跑上限推导参数非法", model.ErrBadOption)
	}
	return nil
}

// DesignMissed 返回标定停机错过的轮次。
func (c RangeConfig) DesignMissed() int {
	return schedule.Missed(0, c.DesignOutageSec, c.Cycle)
}

// pressureOK 报告单个业务日补 backfill 轮是否满足下游压力预算。
func (c RangeConfig) pressureOK(backfill int) bool {
	waves := (backfill + c.Lanes - 1) / c.Lanes
	return waves*c.ServiceSec <= c.PeakBudgetSec && backfill/c.Lanes <= c.SaturationBudget
}

// Bounds 推导补跑上限的可行整数区间 [Min,Max]（每业务日补跑轮次）。
//
//   - 下限 Min：数据完整性约束。设计停机错过 N 轮，最多允许放弃 MissingBudget
//     轮，故 Min = max(1, N-MissingBudget)。下限端宁可留下缺口，也要把恢复
//     期压短。
//   - 上限 Max：下游压力约束。取仍满足 PeakBudgetSec（峰值堆积时长）与
//     SaturationBudget（全通道打满次数）的最大轮次；再大一档就会超过现状看板
//     的压力，违背“不能再恶化”的前提。
//
// 两个约束不交时返回 ErrEmptyRange——那意味着需要扩容下游或放宽完整性目标，
// 而不是在现有容量里找值。
//
// 标定参数下 Min=5（7 轮最多放弃 2 轮）、Max=8（8 轮仍是 3 波、打满 2 次，
// 与现状持平；9 轮会打满 3 次）。上限高于设计停机的 7 轮并不矛盾：标定停机
// 只是校准点，上限真正约束的是更长的停机（例如 24 小时首个业务日错过 23 轮，
// 仍按 8 轮封顶）。
func (c RangeConfig) Bounds() (int, int, error) {
	if err := c.Validate(); err != nil {
		return 0, 0, err
	}
	n := c.DesignMissed()
	if n <= 0 {
		return 0, 0, fmt.Errorf("%w: 设计停机没有错过轮次", ErrEmptyRange)
	}
	lo := n - c.MissingBudget
	if lo < 1 {
		lo = 1
	}
	if !c.pressureOK(lo) {
		return 0, 0, fmt.Errorf("%w: 完整性下限%d轮已超下游压力预算", ErrEmptyRange, lo)
	}
	hi := lo
	for c.pressureOK(hi + 1) {
		hi++
	}
	if hi < lo {
		return 0, 0, ErrEmptyRange
	}
	return lo, hi, nil
}

// Recommend 返回区间内的默认上限：取下界上方一档（留一档裕量），
// 同时不超过上限。标定参数下 lo=5、hi=8 -> 推荐 6。
func (c RangeConfig) Recommend() (int, error) {
	lo, hi, err := c.Bounds()
	if err != nil {
		return 0, err
	}
	rec := lo
	if rec < hi {
		rec++
	}
	return rec, nil
}

// InRange 报告 cap 是否落在可行区间（cap<=0/不限 不算）。
func (c RangeConfig) InRange(cap int) bool {
	lo, hi, err := c.Bounds()
	return err == nil && cap >= lo && cap <= hi
}

// AblationRow 是全量补齐 / 只补最后一轮的对照片。
type AblationRow struct {
	Policy       string  // 策略名
	Rounds       int     // 该业务日补跑轮次
	Waves        int     // 下游波数
	PeakSec      int     // 最老一轮等待
	Saturated    int     // 全通道打满次数
	Missing      int     // 数据缺口轮次
	Completeness float64 // 完整度
}

// Ablation 返回标定停机场景下“全量补齐 vs 只补最后一轮”的对照。
// 全量补齐的上限按 0（不限）处理；只补最后一轮固定补 1 轮。
func Ablation() []AblationRow {
	n := DefaultRangeConfig().DesignMissed()
	full := MeasureBatch(n, 0)
	last := MeasureBatch(1, 0)
	return []AblationRow{
		{
			Policy:       "全量补齐（不限）",
			Rounds:       full.Backfill,
			Waves:        full.Waves,
			PeakSec:      full.PeakSec,
			Saturated:    full.Saturated,
			Missing:      full.Missing,
			Completeness: full.Completeness,
		},
		{
			Policy:       "只补最后一轮",
			Rounds:       last.Backfill,
			Waves:        last.Waves,
			PeakSec:      last.PeakSec,
			Saturated:    last.Saturated,
			Missing:      n - 1,
			Completeness: float64(1) / float64(n),
		},
	}
}

// BacklogRatio 返回全量补齐与只补最后一轮的峰值堆积时长倍数。
func BacklogRatio() float64 {
	rows := Ablation()
	if len(rows) != 2 || rows[1].PeakSec == 0 {
		return 0
	}
	return float64(rows[0].PeakSec) / float64(rows[1].PeakSec)
}

// Scenario 是一个停机情景。
type Scenario struct {
	Name      string
	OutageSec int
}

// CanonicalScenarios 返回核对用的停机情景组合。
func CanonicalScenarios() []Scenario {
	return []Scenario{
		{Name: "停机6小时", OutageSec: 6 * 3600},
		{Name: "停机12小时", OutageSec: 12 * 3600},
		{Name: "停机24小时", OutageSec: 24 * 3600},
		{Name: "停机48小时", OutageSec: 48 * 3600},
	}
}

// ScenarioRow 是一个情景在给定上限下的结果。
type ScenarioRow struct {
	Name         string
	OutageSec    int
	Days         int     // 涉及业务日数
	Missed       int     // 错过轮次总数
	Backfilled   int     // 实际补跑轮次总数
	Missing      int     // 数据缺口轮次总数
	Completeness float64 // 完整度
	PeakSec      int     // 各业务日峰值堆积时长的最大值
	Saturated    int     // 各业务日打满次数的最大值
	FullDays     int     // 完整度 100% 的业务日数
}

// PortfolioResult 是一组情景在给定上限下的汇总。
type PortfolioResult struct {
	Cap            int
	Rows           []ScenarioRow
	Missed         int
	Backfilled     int
	Missing        int
	Completeness   float64
	WorstPeakSec   int
	WorstSaturated int
	Days           int
	FullDays       int
}

// Evaluate 在给定每业务日上限下跑一组停机情景。上限按业务日生效，
// 因此停机跨日时每个业务日各自截断；cap<=0 表示不限。
func Evaluate(c RangeConfig, scenarios []Scenario, cap int) (PortfolioResult, error) {
	if err := c.Validate(); err != nil {
		return PortfolioResult{}, err
	}
	const lastRun = 4 * 3600 // 04:00 UTC，所有情景从同一业务日的 04:00 开始停机
	res := PortfolioResult{Cap: cap}
	for _, sc := range scenarios {
		batches, err := Split(model.Plan{Every: c.Cycle, Catch: true, MaxRun: cap},
			lastRun, lastRun+sc.OutageSec, 0, DaySec)
		if err != nil {
			return PortfolioResult{}, err
		}
		row := ScenarioRow{Name: sc.Name, OutageSec: sc.OutageSec, Days: len(batches)}
		for _, b := range batches {
			m := MeasureBatch(b.Missed, cap)
			row.Missed += m.Missed
			row.Backfilled += m.Backfill
			row.Missing += m.Missing
			if m.PeakSec > row.PeakSec {
				row.PeakSec = m.PeakSec
			}
			if m.Saturated > row.Saturated {
				row.Saturated = m.Saturated
			}
			if m.Missing == 0 {
				row.FullDays++
			}
		}
		if row.Missed > 0 {
			row.Completeness = float64(row.Backfilled) / float64(row.Missed)
		} else {
			row.Completeness = 1
		}
		res.Rows = append(res.Rows, row)
		res.Missed += row.Missed
		res.Backfilled += row.Backfilled
		res.Missing += row.Missing
		res.Days += row.Days
		res.FullDays += row.FullDays
		if row.PeakSec > res.WorstPeakSec {
			res.WorstPeakSec = row.PeakSec
		}
		if row.Saturated > res.WorstSaturated {
			res.WorstSaturated = row.Saturated
		}
	}
	if res.Missed > 0 {
		res.Completeness = float64(res.Backfilled) / float64(res.Missed)
	} else {
		res.Completeness = 1
	}
	return res, nil
}

// EndpointCheck 是区间两端核对结果。
type EndpointCheck struct {
	Lo RangeBound
	Hi RangeBound
}

// RangeBound 是一端的上限与压力/完整性指标。
type RangeBound struct {
	Cap             int
	PeakSec         int
	Saturated       int
	Missed          int
	Backfilled      int
	Missing         int
	Completeness    float64
	FullDays        int
	Days            int
	DesignMissing   int // 设计停机（6h/7轮）在该上限下的缺口
	DesignPeakSec   int
	DesignSaturated int
}

// Endpoints 计算可行区间两端在同一组停机情景下的压力与完整性指标。
// 两端的差值即“下游压力换数据完整性”的兑换率：上限越小，堆积与打满越轻，
// 但每次停机留下的缺口越多；上限越大则相反。
func Endpoints(c RangeConfig, scenarios []Scenario) (*EndpointCheck, error) {
	lo, hi, err := c.Bounds()
	if err != nil {
		return nil, err
	}
	mk := func(cap int) (RangeBound, error) {
		res, err := Evaluate(c, scenarios, cap)
		if err != nil {
			return RangeBound{}, err
		}
		n := c.DesignMissed()
		dm := MeasureBatch(n, cap)
		return RangeBound{
			Cap:             cap,
			PeakSec:         res.WorstPeakSec,
			Saturated:       res.WorstSaturated,
			Missed:          res.Missed,
			Backfilled:      res.Backfilled,
			Missing:         res.Missing,
			Completeness:    res.Completeness,
			FullDays:        res.FullDays,
			Days:            res.Days,
			DesignMissing:   dm.Missing,
			DesignPeakSec:   dm.PeakSec,
			DesignSaturated: dm.Saturated,
		}, nil
	}
	l, err := mk(lo)
	if err != nil {
		return nil, err
	}
	h, err := mk(hi)
	if err != nil {
		return nil, err
	}
	return &EndpointCheck{Lo: l, Hi: h}, nil
}
