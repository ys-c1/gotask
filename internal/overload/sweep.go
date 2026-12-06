package overload

// SweepPoint 是一个硬阈值扫描点的结果。
type SweepPoint struct {
	HardTicks           int     `json:"hard_ticks"`
	SoftTicks           int     `json:"soft_ticks"`
	Drops               int     `json:"drops"`
	MisDrops            int     `json:"mis_drops"`
	ValueHighDrops      int     `json:"value_high_drops"`
	CorrectDrops        int     `json:"correct_drops"`
	MisShare            float64 `json:"mis_share"`
	BPTimeoutDrops      int     `json:"bp_timeout_drops"`
	UnthrottleableDrops int     `json:"unthrottleable_drops"`
	ValueEvictions      int     `json:"value_evictions"`
	BlockedEvents       int     `json:"blocked_events"`
	BlockSumTicks       int64   `json:"block_sum_ticks"`
	BlockAvgTicks       float64 `json:"block_avg_ticks"`
	BlockMaxTicks       int     `json:"block_max_ticks"`
}

// PointFromReport 把一次 Report 压成扫描点。
func PointFromReport(r *Report) SweepPoint {
	return SweepPoint{
		HardTicks:           r.Config.HardTicks,
		SoftTicks:           r.Config.SoftTicks,
		Drops:               r.Drops,
		MisDrops:            r.MisDrops,
		ValueHighDrops:      r.ValueHighDrop,
		CorrectDrops:        r.CorrectDrops,
		MisShare:            r.MisShare,
		BPTimeoutDrops:      r.DropByReason[ReasonBPTimeout],
		UnthrottleableDrops: r.DropByReason[ReasonUnthrottleable],
		ValueEvictions:      r.DropByReason[ReasonValueEvict],
		BlockedEvents:       r.BlockedEvents,
		BlockSumTicks:       r.BlockSum,
		BlockAvgTicks:       r.BlockAvg,
		BlockMaxTicks:       r.BlockMax,
	}
}

// SweepHard 固定下沿 SoftTicks，扫描上沿 HardTicks 网格。
// 每个点都用同一份场景独立起跑（初始积压复制，互不污染）。
func SweepHard(sc *Scenario, soft int, hardGrid []int) ([]SweepPoint, error) {
	if soft <= 0 {
		soft = sc.Cfg.SoftTicks
	}
	pts := make([]SweepPoint, 0, len(hardGrid))
	for _, h := range hardGrid {
		if h <= soft {
			continue
		}
		cfg := sc.Cfg
		cfg.SoftTicks = soft
		cfg.HardTicks = h
		// 档距 EscalStep 保持场景固定值，保证不同 H 下年龄→档位映射一致，
		// 扫描只改变“何时从反压切到丢弃”的上沿。
		r, err := RunWithConfig(sc, cfg, ModeBackpressure, nil)
		if err != nil {
			return nil, err
		}
		pts = append(pts, PointFromReport(r))
	}
	return pts, nil
}

// EndpointMetrics 是区间某一端策略的代价快照。
type EndpointMetrics struct {
	Label     string     `json:"label"`
	SoftTicks int        `json:"soft_ticks"`
	HardTicks int        `json:"hard_ticks"`
	Point     SweepPoint `json:"point"`
}

// EndpointCheckResult 是区间两端核对结果。
//
// 下沿端（Lower）：阻塞一到 T_lo 附近就切丢弃（过渡带收敛为 1 tick），
// 上游阻塞最短，但丢得最多、误丢最多；
// 上沿端（Upper）：允许在 [T_lo,T_hi] 内逐级降速，阻塞容忍到 T_hi，
// 误丢最少，但上游阻塞时长最长。
//
// 两个差值就是题面要求核对的“区间两端误丢条数与上游阻塞时长的差值”：
//
//	ΔMisDrops = Lower.MisDrops - Upper.MisDrops   （早切丢弃多误丢的条数）
//	ΔBlockSum = Upper.BlockSum - Lower.BlockSum   （耐受反压多阻塞的 tick 总量）
//	ΔBlockMax = Upper.BlockMax - Lower.BlockMax   （单源/单事件最大阻塞差）
//	ΔDrops    = Lower.Drops - Upper.Drops
func EndpointDelta(sc *Scenario, lo, hi int) (*EndpointCheckResult, error) {
	base := sc.Cfg
	// 下沿端：区间在 lo 处收敛，Hard=lo+1，等价于“到下沿即丢”。
	cfgLo := base
	cfgLo.SoftTicks = lo
	cfgLo.HardTicks = lo + 1
	rLo, err := RunWithConfig(sc, cfgLo, ModeBackpressure, nil)
	if err != nil {
		return nil, err
	}
	// 上沿端：完整过渡带 [lo, hi]。
	cfgHi := base
	cfgHi.SoftTicks = lo
	cfgHi.HardTicks = hi
	rHi, err := RunWithConfig(sc, cfgHi, ModeBackpressure, nil)
	if err != nil {
		return nil, err
	}
	pLo := PointFromReport(rLo)
	pHi := PointFromReport(rHi)
	return &EndpointCheckResult{
		Lower:         EndpointMetrics{Label: "区间下沿 T_lo（到点即丢，保护上游）", SoftTicks: lo, HardTicks: lo + 1, Point: pLo},
		Upper:         EndpointMetrics{Label: "区间上沿 T_hi（分级降速耐受到底）", SoftTicks: lo, HardTicks: hi, Point: pHi},
		DeltaMisDrops: pLo.MisDrops - pHi.MisDrops,
		DeltaDrops:    pLo.Drops - pHi.Drops,
		DeltaBlockSum: pHi.BlockSumTicks - pLo.BlockSumTicks,
		DeltaBlockMax: pHi.BlockMaxTicks - pLo.BlockMaxTicks,
	}, nil
}

// EndpointCheckResult 携带两端差值（单独定义以便 JSON 序列化）。
type EndpointCheckResult struct {
	Lower         EndpointMetrics `json:"lower"`
	Upper         EndpointMetrics `json:"upper"`
	DeltaMisDrops int             `json:"delta_mis_drops_lower_minus_upper"`
	DeltaDrops    int             `json:"delta_drops_lower_minus_upper"`
	DeltaBlockSum int64           `json:"delta_block_sum_upper_minus_lower_ticks"`
	DeltaBlockMax int             `json:"delta_block_max_upper_minus_lower_ticks"`
}

// RecommendedBand 是根据扫描曲线给出的推荐切换区间与选点理由。
type RecommendedBand struct {
	SoftTicks int    `json:"soft_ticks"`
	HardTicks int    `json:"hard_ticks"`
	SoftMS    int    `json:"soft_ms"`
	HardMS    int    `json:"hard_ms"`
	Reason    string `json:"reason"`
	KneeHard  int    `json:"knee_hard_ticks"`
}
