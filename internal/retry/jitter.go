// 抖动退避：在指数退避上叠加随机抖动，抖动在“重新入队时刻”计算，
// 幅度按当前队列填充率自适应（长队列放宽、短队列收紧）。
package retry

import "math/rand"

// Mode 选抖动算法。
type Mode int

const (
	// NoJitter 不加抖动，退避点完全确定（仅用于对照）。
	NoJitter Mode = iota
	// FullJitter 全抖动：delay ∈ [0, 2αd]，期望仍是 d，打散最均匀。
	FullJitter
	// EqualJitter 等抖动：delay ∈ [d(1-α), d(1+α)]，均值严格等于 d。
	EqualJitter
	// Decorrelated 去相关抖动：在前一次退避与 cap 之间随机增长，多轮退避不相关。
	Decorrelated
)

// Rand 是仿真与生产共用的随机源接口；生产用 *rand.Rand，仿真可注入确定性源。
type Rand interface {
	Float64() float64
}

// Plan 是一次重试策略的完整描述。所有字段为零值时即等价于无抖动指数退避。
type Plan struct {
	BaseMS   int // 基础退避
	CapMS    int // 退避上限
	MaxTimes int // 最大重试次数
	Mode     Mode
	AlphaMin float64 // 队列空时的抖动占比（收紧端）
	AlphaMax float64 // 队列满时的抖动占比（放宽端）
	R        Rand    // 为空时退化为确定性退避，便于测试
}

// Saturation 返回队列填充率，截断到 [0,1]。capacity<=0 时按满队列处理（保守放宽）。
func Saturation(queueLen, capacity int) float64 {
	if capacity <= 0 {
		return 1
	}
	s := float64(queueLen) / float64(capacity)
	if s < 0 {
		return 0
	}
	if s > 1 {
		return 1
	}
	return s
}

// AdaptiveAlpha 按队列长度在 [AlphaMin, AlphaMax] 之间线性插值。
// 长队列放宽（给下游更多喘息窗口），短队列收紧（避免无谓拉长尾延迟）。
func (p Plan) AdaptiveAlpha(queueLen, capacity int) float64 {
	lo, hi := p.AlphaMin, p.AlphaMax
	if lo < 0 {
		lo = 0
	}
	if hi < lo {
		hi = lo
	}
	return lo + (hi-lo)*Saturation(queueLen, capacity)
}

// NextDelay 算第 attempt 次失败后、重新入队前的等待毫秒数。
// attempt 从 1 开始；queueLen/capacity 是“本次重新入队时刻”的队列快照，
// 因此抖动天然锚定在入队时刻，而不是任务创建时刻。
func (p Plan) NextDelay(attempt, queueLen, capacity int) int {
	if attempt <= 0 || p.BaseMS <= 0 {
		return 0
	}
	d := p.BaseMS
	for i := 1; i < attempt; i++ {
		d *= 2
	}
	if p.CapMS > 0 && d > p.CapMS {
		d = p.CapMS
	}
	if p.Mode == NoJitter || p.R == nil {
		return d
	}
	alpha := p.AdaptiveAlpha(queueLen, capacity)
	if alpha <= 0 {
		return d
	}
	df := float64(d)
	switch p.Mode {
	case FullJitter:
		// 均匀分布 [0, 2αd]，均值 αd；配合 α→1 即标准 full jitter [0,d]。
		return clampInt(2*alpha*df*p.R.Float64(), 0, p.CapMS)
	case EqualJitter:
		// 围绕 d 对称铺开，均值严格为 d。
		return clampInt(df*(1+alpha*(2*p.R.Float64()-1)), 0, p.CapMS)
	case Decorrelated:
		// d * (1 + α*(2u-1))，每轮独立抽样，轮次间不相关。
		return clampInt(df*(1+alpha*(2*p.R.Float64()-1)), 0, p.CapMS)
	default:
		return d
	}
}

func clampInt(v, lo float64, capMS int) int {
	if v < lo {
		v = lo
	}
	if capMS > 0 && v > float64(capMS) {
		v = float64(capMS)
	}
	return int(v + 0.5)
}

// 保证 *rand.Rand 满足 Rand。
var _ Rand = (*rand.Rand)(nil)
