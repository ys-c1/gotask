package isolation

import (
	"math"
	"sort"
)

// Collision 是一笔「实时记录被陈旧回填覆盖」的明细。
type Collision struct {
	Table    string `json:"table"`
	Key      string `json:"key"`
	LiveAt   int    `json:"liveAt"`   // 受害实时写的原始到达时间
	BfAt     int    `json:"bfAt"`     // 回填写落地时间
	DelaySec int    `json:"delaySec"` // 覆盖延迟 = BfAt - LiveAt（事故特征约 600s）
	LiveGen  int    `json:"liveGen"`
	BfGen    int    `json:"bfGen"`
}

// TableMetrics 是单表核算结果。
type TableMetrics struct {
	Table             string  `json:"table"`
	Tier              Tier    `json:"tier"`
	WindowSec         int     `json:"windowSec"`
	ExactConfig       bool    `json:"exactConfig"`
	Live              int     `json:"live"`
	Backfill          int     `json:"backfill"`
	BfSkippedByWindow int     `json:"bfSkippedByWindow"`
	Overwritten       int     `json:"overwritten"`
	Ratio             float64 `json:"ratio"`
	OverwrittenKeys   int     `json:"overwrittenKeys"`
	Queued            int     `json:"queued"`
	MaxQueueDepth     int     `json:"maxQueueDepth"`
	QueueHoldMaxSec   int     `json:"queueHoldMaxSec"`
	QueueApplyLagMax  int     `json:"queueApplyLagMaxSec"`
	DrainSec          int     `json:"drainSec"`
	BackfillWorkSec   int     `json:"backfillWorkSec"`
	ElapsedSec        int     `json:"elapsedSec"`
	ClobberDelayMean  float64 `json:"clobberDelayMeanSec"`
}

// Result 是一次仿真的核对结果。
type Result struct {
	Mode  Mode   `json:"mode"`
	Seed  int64  `json:"seed"`
	Error string `json:"error,omitempty"`

	LiveTotal  int `json:"liveTotal"`
	BfTotal    int `json:"backfillTotal"`
	BfExecuted int `json:"backfillExecuted"`
	// BfSkippedByWindow 被时间窗口判定为「必须避开」而本轮跳过的回填写条数。
	BfSkippedByWindow int `json:"bfSkippedByWindow"`

	// Overwritten 被陈旧回填实际覆盖的实时记录条数（LWW 回放中 BF 替换当前 live 值的次数）。
	Overwritten int `json:"overwritten"`
	// OverwriteRatio 覆盖实时数据占比 = Overwritten / LiveTotal；抖动峰值也用占比衡量。
	OverwriteRatio  float64 `json:"overwriteRatio"`
	OverwrittenKeys int     `json:"overwrittenKeys"`

	// 队列核算。
	Queued           int `json:"queued"`
	MaxQueueDepth    int `json:"maxQueueDepth"`
	QueueHoldMaxSec  int `json:"queueHoldMaxSec"`
	QueueApplyLagMax int `json:"queueApplyLagMaxSec"`
	DrainSec         int `json:"drainSec"`

	// 耗时核算（秒）。
	BackfillWorkSec int `json:"backfillWorkSec"` // 已执行回填写的处理工作量之和
	ElapsedSec      int `json:"elapsedSec"`      // 端到端：最后一笔有效写入（含队列回放）的时刻

	// ClobberDelayMeanSec 覆盖延迟均值（核对「十分钟后」特征）。
	ClobberDelayMeanSec float64 `json:"clobberDelayMeanSec"`

	Windows  []AvoidWindow  `json:"windows"`
	PerTable []TableMetrics `json:"perTable"`
	// Collisions 覆盖明细（最多保留 20 条，供抽样核对）。
	Collisions []Collision `json:"collisions,omitempty"`
}

// Run 在给定配置与参数下跑一次配对仿真。
// cfg 为 nil 时用 DefaultConfig；p.Mode 为空时取 ModeUnisolated。
func Run(p Params, cfg *Config) (*Result, error) {
	if cfg == nil {
		cfg = DefaultConfig()
	}
	if p.Mode == "" {
		p.Mode = ModeUnisolated
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	sc, err := Generate(p)
	if err != nil {
		return nil, err
	}

	res := &Result{
		Mode:    p.Mode,
		Seed:    p.Seed,
		Windows: cfg.AvoidWindows(p.RunStartSec, tableNames(p.Tables)),
	}
	tm := make(map[string]*TableMetrics, len(p.Tables))
	for _, sp := range p.Tables {
		pol, exact := cfg.PolicyFor(sp.Name)
		tm[sp.Name] = &TableMetrics{
			Table: sp.Name, Tier: sp.Tier, WindowSec: pol.WindowSec, ExactConfig: exact,
			Live: sp.LiveN,
		}
	}

	useQueue := p.Mode == ModeIsolated || p.Mode == ModeQueueOnly
	useWindow := p.Mode == ModeIsolated || p.Mode == ModeWindowOnly

	// 1) 闸门队列：隔离期到达的实时写先入队，结束后 FIFO 回放（改写 ApplyAt）。
	if useQueue {
		for _, sp := range p.Tables {
			pol, _ := cfg.PolicyFor(sp.Name)
			if pol.Queue {
				applyGate(sc.Live, sp.Name, pol, p.RunStartSec, tm[sp.Name])
			}
		}
	}

	// 2) 时间窗口裁剪：命中避让区间的回填写本轮不执行（顺延下一周期）。
	events := make([]*Write, 0, len(sc.Live)+len(sc.BF))
	for _, w := range sc.Live {
		events = append(events, w)
	}
	for _, w := range sc.BF {
		tm[w.Table].Backfill++
		if useWindow {
			pol, _ := cfg.PolicyFor(w.Table)
			if pol.WindowSec > 0 && w.RangeAt > w.At-pol.WindowSec {
				res.BfSkippedByWindow++
				tm[w.Table].BfSkippedByWindow++
				continue
			}
		}
		res.BfExecuted++
		tm[w.Table].BackfillWorkSec += w.CostSec
		res.BackfillWorkSec += w.CostSec
		events = append(events, w)
	}
	res.LiveTotal = len(sc.Live)
	res.BfTotal = len(sc.BF)

	// 3) 按有效落库时间排序做 LWW 回放。同一时刻让实时写排在回填之后，
	//    即同戳时以实时新版本为准（保守地不把同戳判为覆盖）。
	sort.SliceStable(events, func(i, j int) bool {
		ti, tj := effectiveTime(events[i]), effectiveTime(events[j])
		if ti != tj {
			return ti < tj
		}
		return sourceRank(events[i].Source) < sourceRank(events[j].Source)
	})

	cur := map[string]*Write{}
	keys := map[string]bool{}
	var delaySum int64
	var delayN int64
	delaySumByTable := map[string]int64{}
	delayNByTable := map[string]int64{}
	for _, e := range events {
		key := e.Table + "\x00" + e.Key
		old := cur[key]
		if e.Source == SourceBackfill && old != nil && old.Source == SourceLive && e.Gen < old.Gen {
			res.Overwritten++
			keys[key] = true
			m := tm[e.Table]
			m.Overwritten++
			m.OverwrittenKeys++
			delay := e.At - old.At
			if delay < 0 {
				delay = 0
			}
			delaySum += int64(delay)
			delayN++
			delaySumByTable[e.Table] += int64(delay)
			delayNByTable[e.Table]++
			if len(res.Collisions) < 20 {
				res.Collisions = append(res.Collisions, Collision{
					Table: e.Table, Key: e.Key, LiveAt: old.At, BfAt: e.At,
					DelaySec: delay, LiveGen: old.Gen, BfGen: e.Gen,
				})
			}
		}
		cur[key] = e
	}
	res.OverwrittenKeys = len(keys)
	if res.LiveTotal > 0 {
		res.OverwriteRatio = float64(res.Overwritten) / float64(res.LiveTotal)
	}
	if delayN > 0 {
		res.ClobberDelayMeanSec = float64(delaySum) / float64(delayN)
	}
	for name, m := range tm {
		if n := delayNByTable[name]; n > 0 {
			m.ClobberDelayMean = float64(delaySumByTable[name]) / float64(n)
		}
	}

	// 4) 队列与耗时汇总。
	for _, w := range sc.Live {
		m := tm[w.Table]
		if w.Queued {
			res.Queued++
			m.Queued++
			if h := w.ReleaseAt - w.EnqueueAt; h > m.QueueHoldMaxSec {
				m.QueueHoldMaxSec = h
			}
			if lag := w.ApplyAt - w.At; lag > m.QueueApplyLagMax {
				m.QueueApplyLagMax = lag
			}
		}
		if t := effectiveTime(w); t > m.ElapsedSec {
			m.ElapsedSec = t
		}
	}
	for _, w := range events {
		if w.Source == SourceBackfill {
			if t := effectiveTime(w); t > tm[w.Table].ElapsedSec {
				tm[w.Table].ElapsedSec = t
			}
		}
		if t := effectiveTime(w); t > res.ElapsedSec {
			res.ElapsedSec = t
		}
	}
	for _, sp := range p.Tables {
		m := tm[sp.Name]
		pol, _ := cfg.PolicyFor(sp.Name)
		if pol.Queue && useQueue {
			q := countQueued(sc.Live, sp.Name)
			if q > m.MaxQueueDepth {
				m.MaxQueueDepth = q // 闸门在 ReleaseAt 前不释放，峰值深度=入队总数
			}
			if pol.DrainRatePerSec > 0 && q > 0 {
				m.DrainSec = (q + pol.DrainRatePerSec - 1) / pol.DrainRatePerSec
			}
		}
		if m.Live > 0 {
			m.Ratio = float64(m.Overwritten) / float64(m.Live)
		}
		res.MaxQueueDepth = maxInt(res.MaxQueueDepth, m.MaxQueueDepth)
		res.QueueHoldMaxSec = maxInt(res.QueueHoldMaxSec, m.QueueHoldMaxSec)
		res.QueueApplyLagMax = maxInt(res.QueueApplyLagMax, m.QueueApplyLagMax)
		res.DrainSec = maxInt(res.DrainSec, m.DrainSec)
		res.PerTable = append(res.PerTable, *m)
	}
	return res, nil
}

// applyGate 把表内闸门区间 [runStart, runStart+GateHold) 到达的实时写
// 标记入队，并按 FIFO + 回放速率改写 ApplyAt。
func applyGate(live []*Write, table string, pol Policy, runStart int, m *TableMetrics) {
	gateEnd := runStart + pol.GateHold()
	var q []*Write
	for _, w := range live {
		if w.Table != table {
			continue
		}
		if w.At >= runStart && w.At < gateEnd {
			w.Queued = true
			w.EnqueueAt = w.At
			w.ReleaseAt = gateEnd
			q = append(q, w)
		}
	}
	sort.SliceStable(q, func(i, j int) bool {
		if q[i].At != q[j].At {
			return q[i].At < q[j].At
		}
		return q[i].Seq < q[j].Seq
	})
	rate := pol.DrainRatePerSec
	for i, w := range q {
		if rate > 0 {
			w.ApplyAt = gateEnd + i/rate
		} else {
			w.ApplyAt = gateEnd
		}
	}
}

func countQueued(live []*Write, table string) int {
	n := 0
	for _, w := range live {
		if w.Table == table && w.Queued {
			n++
		}
	}
	return n
}

func effectiveTime(w *Write) int {
	if w.Source == SourceLive {
		return w.ApplyAt
	}
	return w.At
}

func sourceRank(s Source) int {
	if s == SourceBackfill {
		return 0
	}
	return 1
}

func tableNames(ts []TableSpec) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.Name)
	}
	return out
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// RatioPercent 把占比格式化为百分数（保留两位小数），供报告与 CLI 使用。
func RatioPercent(r float64) float64 { return math.Round(r*10000) / 100 }
