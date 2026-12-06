package priority

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
)

// Spec 是老化对照仿真的标定工作负载。
//
// 时间单位为秒，单工人、非抢占、工作保守。场景复刻题述“忙碌的一天”：
// 早晨有一批高优积压 InitialHigh 个；高优按泊松到达（速率 HighRate），
// 全天大部分决策点高优队列都有货；低优按 LowRate 稀疏到达。
// 优先级档位与 event.Rule 一致取 10（高）/1（低），跨度 ΔP=9。
type Spec struct {
	Seed            int64   // 固定随机种子，保证结果可复现
	Horizon         int     // 观察窗口（一天 = 86400 秒）
	ServiceSec      int     // 单个任务服务时长（秒）
	HighPrio        int     // 高优基础优先级
	LowPrio         int     // 低优基础优先级
	HighRate        float64 // 高优到达速率（个/秒）
	LowRate         float64 // 低优到达速率（个/秒）
	InitialHigh     int     // t=0 的早晨高优积压数
	StarveThreshold int     // 低优饥饿阈值（秒）：等待达到即计饥饿
	HighSLA         int     // 高优延迟 SLA（秒）：等待超过即计超时
}

// DefaultSpec 返回报告使用的标定场景。参数经扫描标定，使无老化基线呈现
// “低优数小时跑不上”的症状（低优 p95/最大等待约 7 小时、约一半低优等待
// 超过 1 小时），并在推荐系数附近把尾部等待压缩到约 1 小时，复现题述
// “有老化与没老化低优等待差约六倍”的对照量级。
func DefaultSpec() Spec {
	return Spec{
		Seed:            20261207,
		Horizon:         86400,
		ServiceSec:      60,
		HighPrio:        10,
		LowPrio:         1,
		HighRate:        0.80 / 60.0, // 高优 offered load ≈ 0.80
		LowRate:         0.09 / 60.0, // 低优 offered load ≈ 0.09
		InitialHigh:     60,          // t=0 的早晨高优积压（约 60 分钟高优工作量）
		StarveThreshold: 3600,        // 饥饿线：1 小时
		HighSLA:         600,         // 高优 SLA：10 分钟（≈10 个服务时长）
	}
}

// TaskRecord 是单个任务的仿真记录。
type TaskRecord struct {
	ID         string  `json:"id"`
	Class      string  `json:"class"`
	Priority   int     `json:"priority"`
	EnqueuedAt int     `json:"enqueued_at"`
	Start      int     `json:"start"`
	Wait       int     `json:"wait"`
	Score      float64 `json:"score_at_start"`
}

// ClassMetrics 是一个优先级分组的指标。
type ClassMetrics struct {
	Class        string  `json:"class"`
	Priority     int     `json:"priority"`
	Total        int     `json:"total"`
	Served       int     `json:"served"`
	DayUnstarted int     `json:"day_unstarted"`
	MeanWaitSec  float64 `json:"mean_wait_sec"`
	P50WaitSec   float64 `json:"p50_wait_sec"`
	P95WaitSec   float64 `json:"p95_wait_sec"`
	P99WaitSec   float64 `json:"p99_wait_sec"`
	MaxWaitSec   float64 `json:"max_wait_sec"`
	BreachCount  int     `json:"breach_count"` // 高优：等待 > HighSLA
	BreachRatio  float64 `json:"breach_ratio"`
	StarveCount  int     `json:"starve_count"` // 低优：等待 >= StarveThreshold
	StarveRatio  float64 `json:"starve_ratio"`
}

// Result 是一次仿真的完整结果。
type Result struct {
	Spec    Spec          `json:"spec"`
	Config  Config        `json:"config"`
	Records []TaskRecord  `json:"records,omitempty"`
	High    *ClassMetrics `json:"high"`
	Low     *ClassMetrics `json:"low"`
	Monitor *Monitor      `json:"monitor,omitempty"`
	Alerts  []Alert       `json:"alerts"`
}

type arrival struct {
	at  int
	it  Item
	ord int
}

// generateArrivals 生成确定性到达序列（固定种子的泊松流 + t=0 高优积压）。
func generateArrivals(s Spec) []arrival {
	rng := rand.New(rand.NewSource(s.Seed))
	var arr []arrival
	ord := 0
	add := func(at int, cls string, prio int, id string) {
		arr = append(arr, arrival{at: at, ord: ord, it: Item{ID: id, Class: cls, Priority: prio, EnqueuedAt: at}})
		ord++
	}
	for i := 0; i < s.InitialHigh; i++ {
		add(0, "high", s.HighPrio, fmt.Sprintf("H-init-%03d", i))
	}
	// 高优泊松到达
	t := 0.0
	i := 0
	for s.HighRate > 0 {
		t += rng.ExpFloat64() / s.HighRate
		at := int(t)
		if at >= s.Horizon {
			break
		}
		add(at, "high", s.HighPrio, fmt.Sprintf("H-%05d", i))
		i++
	}
	// 低优泊松到达（用独立的随机流派生：再开一个源，保证两类互不干扰且可复现）
	rngL := rand.New(rand.NewSource(s.Seed + 1))
	t = 0.0
	i = 0
	for s.LowRate > 0 {
		t += rngL.ExpFloat64() / s.LowRate
		at := int(t)
		if at >= s.Horizon {
			break
		}
		add(at, "low", s.LowPrio, fmt.Sprintf("L-%05d", i))
		i++
	}
	sort.SliceStable(arr, func(a, b int) bool {
		if arr[a].at != arr[b].at {
			return arr[a].at < arr[b].at
		}
		return arr[a].ord < arr[b].ord
	})
	return arr
}

// Run 用给定老化配置跑一次完整仿真，返回分组指标与监控结果。
func Run(s Spec, cfg Config) *Result {
	arr := generateArrivals(s)
	q := New(cfg)
	mon := NewMonitor(s.StarveThreshold, s.StarveThreshold)

	res := &Result{Spec: s, Config: cfg}
	var recs []TaskRecord

	ai := 0
	now := 0
	busyUntil := 0
	for ai < len(arr) || q.Len() > 0 {
		nextArr := math.MaxInt32
		if ai < len(arr) {
			nextArr = arr[ai].at
		}
		nextBusy := math.MaxInt32
		if busyUntil > now {
			nextBusy = busyUntil
		}
		nxt := minInt(nextArr, nextBusy)
		if nxt == math.MaxInt32 {
			break
		}
		now = nxt

		for ai < len(arr) && arr[ai].at <= now {
			pushed := q.Push(arr[ai].it)
			mon.ObserveSubmit(pushed)
			ai++
		}

		if busyUntil <= now && q.Len() > 0 {
			it := q.Pop(now)
			wait := now - it.EnqueuedAt
			score := cfg.Score(it.Priority, wait)
			recs = append(recs, TaskRecord{
				ID: it.ID, Class: it.Class, Priority: it.Priority,
				EnqueuedAt: it.EnqueuedAt, Start: now, Wait: wait, Score: score,
			})
			mon.ObservePop(it, now, wait, score)
			mon.Scan(now, q)
			busyUntil = now + s.ServiceSec
		}
	}

	res.Records = recs
	res.High = summarize(s, "high", s.HighPrio, recs)
	res.Low = summarize(s, "low", s.LowPrio, recs)
	res.Monitor = mon
	res.Alerts = mon.Alerts()
	return res
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func summarize(s Spec, class string, prio int, recs []TaskRecord) *ClassMetrics {
	cm := &ClassMetrics{Class: class, Priority: prio}
	waits := make([]int, 0)
	for _, r := range recs {
		if r.Class != class {
			continue
		}
		cm.Total++
		cm.Served++
		waits = append(waits, r.Wait)
		if r.Start > s.Horizon {
			cm.DayUnstarted++
		}
		if class == "high" && r.Wait > s.HighSLA {
			cm.BreachCount++
		}
		if class == "low" && r.Wait >= s.StarveThreshold {
			cm.StarveCount++
		}
	}
	if len(waits) == 0 {
		return cm
	}
	sort.Ints(waits)
	sum := 0
	maxWait := 0
	for _, w := range waits {
		sum += w
		if w > maxWait {
			maxWait = w
		}
	}
	cm.MeanWaitSec = float64(sum) / float64(len(waits))
	cm.MaxWaitSec = float64(maxWait)
	cm.P50WaitSec = percentile(waits, 0.50)
	cm.P95WaitSec = percentile(waits, 0.95)
	cm.P99WaitSec = percentile(waits, 0.99)
	if cm.Total > 0 {
		cm.BreachRatio = float64(cm.BreachCount) / float64(cm.Total)
		cm.StarveRatio = float64(cm.StarveCount) / float64(cm.Total)
	}
	return cm
}

// percentile 用线性插值取分位数（与常见仿真脚本一致）。
func percentile(sorted []int, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if len(sorted) == 1 {
		return float64(sorted[0])
	}
	k := (float64(len(sorted) - 1)) * q
	f := int(math.Floor(k))
	c := f + 1
	if c >= len(sorted) {
		c = len(sorted) - 1
	}
	return float64(sorted[f]) + (float64(sorted[c])-float64(sorted[f]))*(k-float64(f))
}

// CeilingConfig 构造“老化到最高优先级档即封顶”的推荐配置：
// 低优有效分 = min(HighPrio, LowPrio + α*wait)。
func CeilingConfig(alpha float64, highPrio int) Config {
	return Config{Rate: alpha, Ceiling: float64(highPrio)}
}

// SaturationSpec 返回“高优持续饱和”的压力场景，用于直接验证题述因果：
// 高优到达速率≈服务速率（ρ_H≈1）且 t=0 有 200 个高优积压，低优以
// 12 个/小时到达。整体容量超载，考察的是排序机制能否给低优有界等待，
// 而不是容量规划；固定种子 77，结果可复现。
func SaturationSpec() Spec {
	s := DefaultSpec()
	s.Seed = 77
	s.InitialHigh = 200
	s.HighRate = 1.0 / float64(s.ServiceSec)
	s.LowRate = 12.0 / 3600.0
	return s
}

// SweepRow 是系数扫描中的一行。
type SweepRow struct {
	Alpha      float64       `json:"alpha"`
	Capped     bool          `json:"capped"`
	High       *ClassMetrics `json:"high"`
	Low        *ClassMetrics `json:"low"`
	AlertCount int           `json:"alert_count"`
	LowStarved int64         `json:"low_starved_at_pop"`
}

// Sweep 对一组 α 跑对照。capped=true 使用天花板封顶（推荐策略）；
// capped=false 使用无上限线性老化（用于复现“低优反超”的失败模式）。
func Sweep(s Spec, alphas []float64, capped bool) []SweepRow {
	rows := make([]SweepRow, 0, len(alphas))
	for _, a := range alphas {
		cfg := Config{Rate: a}
		if capped {
			cfg.Ceiling = float64(s.HighPrio)
		}
		r := Run(s, cfg)
		var lowStarved int64
		if r.Monitor != nil {
			snap := r.Monitor.Snapshot(r.Spec.Horizon)
			if st, ok := snap.Stats["low"]; ok {
				lowStarved = st.Starved
			}
		}
		rows = append(rows, SweepRow{
			Alpha: a, Capped: capped, High: r.High, Low: r.Low,
			AlertCount: len(r.Alerts), LowStarved: lowStarved,
		})
	}
	return rows
}

// NearestRow 返回扫描行中 α 最接近 target 的一行；空切片返回 nil。
// 扫描网格通常已包含解析端点的精确值。
func NearestRow(rows []SweepRow, target float64) *SweepRow {
	if len(rows) == 0 {
		return nil
	}
	best := 0
	bestDist := absFloat(rows[0].Alpha - target)
	for i := 1; i < len(rows); i++ {
		if d := absFloat(rows[i].Alpha - target); d < bestDist {
			bestDist = d
			best = i
		}
	}
	return &rows[best]
}

func absFloat(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

// RangeReport 是系数可行区间的推导结果。
type RangeReport struct {
	Alphas           []float64  `json:"alphas"`
	Rows             []SweepRow `json:"rows"`
	AlphaMin         float64    `json:"alpha_min"` // 下限：满足低优饥饿预算的最小 α
	AlphaMax         float64    `json:"alpha_max"` // 上限：满足高优延迟预算的最大 α
	AlphaRec         float64    `json:"alpha_rec"` // 推荐工作点
	LowStarveBudget  float64    `json:"low_starve_budget"`
	HighBreachBudget float64    `json:"high_breach_budget"`
	LoRow            *SweepRow  `json:"lo_row"`
	HiRow            *SweepRow  `json:"hi_row"`
	RecRow           *SweepRow  `json:"rec_row"`
	BaselineLowMean  float64    `json:"baseline_low_mean_sec"`
	RecLowMean       float64    `json:"rec_low_mean_sec"`
	HeadlineRatio    float64    `json:"headline_ratio"` // 无老化低优均值 / 推荐 α 低优均值
	Feasible         bool       `json:"feasible"`
	Note             string     `json:"note"`
}

// Analyze 扫描并按两条 SLA 预算推导系数区间与两端核对行。
//
// 预算语义（占比，取值 [0,1]）：
//   - lowBudget：低优任务等待 ≥ StarveThreshold 的占比上限；
//   - highBudget：高优任务等待 > HighSLA 的占比上限。
//
// α 从小到大时，低优饥饿占比单调不增、高优超时占比单调不减（天花板策略下
// 最终饱和）。因此可行区间为 [首个满足低优预算的 α, 最后一个满足高优预算的 α]。
func Analyze(s Spec, alphas []float64, lowBudget, highBudget, alphaRec float64) *RangeReport {
	as := append([]float64(nil), alphas...)
	sort.Float64s(as)
	rows := Sweep(s, as, true)

	rep := &RangeReport{
		Alphas: as, Rows: rows,
		LowStarveBudget: lowBudget, HighBreachBudget: highBudget, AlphaRec: alphaRec,
	}
	base := Run(s, Config{})
	rep.BaselineLowMean = base.Low.MeanWaitSec

	idxMin := -1
	for i := range rows {
		if rows[i].Low.StarveRatio <= lowBudget {
			idxMin = i
			break
		}
	}
	idxMax := -1
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].High.BreachRatio <= highBudget {
			idxMax = i
			break
		}
	}
	if idxMin >= 0 {
		rep.AlphaMin = rows[idxMin].Alpha
		rep.LoRow = &rows[idxMin]
	}
	if idxMax >= 0 {
		rep.AlphaMax = rows[idxMax].Alpha
		rep.HiRow = &rows[idxMax]
	}
	if idxMin >= 0 && idxMax >= 0 && idxMin <= idxMax {
		rep.Feasible = true
	} else {
		rep.Note = "给定 SLA 预算下扫描网格内无可行区间，需放宽预算或调整 workload/上限"
	}
	// 推荐点取网格中最接近 alphaRec 的行；若不在区间内则夹到区间。
	recA := alphaRec
	if rep.Feasible {
		if recA < rep.AlphaMin {
			recA = rep.AlphaMin
		}
		if recA > rep.AlphaMax {
			recA = rep.AlphaMax
		}
	}
	best := 0
	bestDist := math.Inf(1)
	for i := range rows {
		if d := math.Abs(rows[i].Alpha - recA); d < bestDist {
			bestDist = d
			best = i
		}
	}
	rep.RecRow = &rows[best]
	rep.AlphaRec = rows[best].Alpha
	rep.RecLowMean = rep.RecRow.Low.MeanWaitSec
	if rep.RecLowMean > 0 {
		rep.HeadlineRatio = rep.BaselineLowMean / rep.RecLowMean
	}
	return rep
}

// CapDemoRow 是“有帽 vs 无帽”在同一极端等待任务上的选择对照。
type CapDemoRow struct {
	Scenario         string  `json:"scenario"`
	CappedLowScore   float64 `json:"capped_low_score"`
	UncappedLowScore float64 `json:"uncapped_low_score"`
	HighScore        float64 `json:"high_score"`
	CappedPick       string  `json:"capped_pick"`
	UncappedPick     string  `json:"uncapped_pick"`
	InversionAvoided bool    `json:"inversion_avoided"`
}

// CapDemo 用一个最小确定性场景演示上限的作用：
// 一个低优任务已等待极久（老化分本应无限增长），同时来了一个全新高优任务。
// 有天花板时低优分被压到高优档（同分按 FIFO 裁决）；无上限时低优分反超高优。
func CapDemo(alpha float64, waitedSec int) []CapDemoRow {
	low := Item{ID: "L-ancient", Class: "low", Priority: 1, EnqueuedAt: 0}
	high := Item{ID: "H-fresh", Class: "high", Priority: 10, EnqueuedAt: waitedSec}
	now := waitedSec

	mk := func(cfg Config) (string, float64, float64) {
		q := New(cfg)
		q.Push(low)
		q.Push(high)
		pick := q.Pop(now)
		ls := cfg.Score(low.Priority, now-low.EnqueuedAt)
		hs := cfg.Score(high.Priority, now-high.EnqueuedAt)
		return pick.ID, ls, hs
	}

	cappedCfg := Config{Rate: alpha, Ceiling: 10}
	uncappedCfg := Config{Rate: alpha}
	capPick, capLS, hs := mk(cappedCfg)
	uncPick, uncLS, _ := mk(uncappedCfg)
	return []CapDemoRow{{
		Scenario:         "古老低优 vs 全新高优",
		CappedLowScore:   capLS,
		UncappedLowScore: uncLS,
		HighScore:        hs,
		CappedPick:       capPick,
		UncappedPick:     uncPick,
		InversionAvoided: capLS <= float64(high.Priority)+1e-9 && uncLS > float64(high.Priority),
	}}
}
