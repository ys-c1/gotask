// Package rate 按数据库实时负载决定回填速率，并做分片配额切分。
package rate

import (
	"fmt"
	"math"
	"time"

	"gotask/internal/model"
)

// Bounds 是回填速率的可调区间，单位批/秒。
// Min 是窗口下限：再慢就扫不完窗口；Max 是扫描器饱和上限：再快也没有收益。
// 区间本身可调；运行值由 Min、连接预算和负载余量在区间内浮动，不写死。
type Bounds struct {
	Min float64
	Max float64
}

// Valid 校验区间。
func (b Bounds) Valid() bool { return b.Min > 0 && b.Max >= b.Min }

// String 返回可直接写进日志的区间文本。
func (b Bounds) String() string {
	return fmt.Sprintf("[%.1f, %.1f] 批/秒", b.Min, b.Max)
}

// Target 按余量 h∈[0,1] 线性取速率：h=0 取 Min，h=1 取 Max。
// 调用方通常传入 h=Headroom()。
func (b Bounds) Target(h float64) float64 {
	return b.Min + (b.Max-b.Min)*clamp01(h)
}

// Load 是一次数据库负载采样。
// CPU 为使用率 0..1；Query 为平均查询耗时相对基线的倍数（1 为健康）。
// 连接数不在这里采样：回填自己会占连接，用总使用率做反馈会自我压制；
// 连接约束统一由 Budget 每轮按线上已用连接重新计算。
type Load struct {
	CPU   float64
	Query float64
}

// Headroom 把两项读数折算成余量 0..1；任一项恶化都会压低余量，
// 不允许“CPU 低但查询慢”蒙混过去。
func (l Load) Headroom() float64 {
	return clamp01(1-l.CPU) * clamp01(1-queryCost(l.Query))
}

func queryCost(mult float64) float64 {
	if mult <= 1 {
		return 0
	}
	if mult >= 2 {
		return 1
	}
	return mult - 1
}

func clamp01(x float64) float64 {
	if x < 0 {
		return 0
	}
	if x > 1 {
		return 1
	}
	return x
}

// Budget 是回填可用的连接预算，每轮按线上当前连接数重算。
// Pool 为连接池上限，Online 为线上当前已用连接，Spare 为留给突发流量的余量，
// BatchSec 为单批占用连接的秒数。
type Budget struct {
	Pool     int
	Online   int
	Spare    int
	BatchSec float64
}

// Conns 返回回填可用连接数；线上已经把池占满时返回 0。
func (b Budget) Conns() int {
	n := b.Pool - b.Online - b.Spare
	if n < 0 {
		return 0
	}
	return n
}

// MaxRate 由 Little 定律给出预算允许的最高速率（批/秒）。
// 预算为 0 时返回 0 而不是错误：这是正常的“线上吃满、回填暂停”。
func (b Budget) MaxRate() (float64, error) {
	if b.Pool <= 0 || b.Online < 0 || b.Spare < 0 || b.BatchSec <= 0 {
		return 0, model.ErrBadOption
	}
	if b.Online+b.Spare > b.Pool {
		return 0, nil
	}
	return float64(b.Conns()) / b.BatchSec, nil
}

// Plan 是一次速率决策。
type Plan struct {
	Rate     float64 // 批/秒；0 表示预算耗尽，本轮暂停
	Batch    int     // 每批行数
	Workers  int     // 并发批数，也就是实际占用的连接数
	Headroom float64 // 决策时的余量，便于日志核对
	Budget   int     // 当轮可用连接数
	RowsPerS float64 // 折算后的行/秒
	// Short 为 true 表示连接预算已低于窗口下限，本轮必然拖慢窗口；
	// 调用方应告警或申请调整窗口/分片，而不是静默降速。
	Short bool
}

// Decide 由区间、负载余量和连接预算给出本次速率。
// 预算低于下限时以预算为准：宁可窗口跑不完，也不能挤掉线上查询。
func Decide(b Bounds, l Load, batch int, bud Budget) (Plan, error) {
	top, err := bud.MaxRate()
	if err != nil {
		return Plan{}, err
	}
	if !b.Valid() || batch <= 0 {
		return Plan{}, model.ErrBadOption
	}
	if top == 0 {
		return Plan{Batch: batch, Budget: 0}, nil
	}
	if top > b.Max {
		top = b.Max
	}
	h := l.Headroom()
	short := top < b.Min
	var r float64
	if short {
		// 预算已经低于窗口下限：保护线上优先，并把窗口风险交给调用方。
		r = top
	} else {
		r = b.Min + (top-b.Min)*h
	}
	if r < 0 {
		r = 0
	}
	if r > top {
		r = top
	}
	workers := int(math.Ceil(r * bud.BatchSec))
	if workers > bud.Conns() {
		workers = bud.Conns()
	}
	if r > 0 && workers < 1 {
		workers = 1
	}
	return Plan{
		Rate:     r,
		Batch:    batch,
		Workers:  workers,
		Headroom: h,
		Budget:   bud.Conns(),
		RowsPerS: r * float64(batch),
		Short:    short,
	}, nil
}

// Controller 在 Decide 之上加爬坡限制，避免负载抖动导致速率来回跳。
// 冷启动从区间下限起步，先让出连接预算，再逐步放量；
// 下调立即生效：预算缩小时必须先让出连接；上调按 ramp 逐步放开。
type Controller struct {
	cur    float64
	inited bool
}

// Update 推进一轮，ramp 取值 (0,1]，常用 0.2~0.5。
func (c *Controller) Update(b Bounds, l Load, batch int, bud Budget, ramp float64) (Plan, error) {
	target, err := Decide(b, l, batch, bud)
	if err != nil {
		return Plan{}, err
	}
	if ramp <= 0 || ramp > 1 {
		ramp = 0.25
	}
	switch {
	case !c.inited:
		// 冷启动只取到下限；预算更紧时以预算为准。
		c.cur = target.Rate
		if b.Min < c.cur {
			c.cur = b.Min
		}
		c.inited = true
	case target.Rate < c.cur:
		// 安全方向不设爬坡，避免线上压力上来时回填还慢慢退。
		c.cur = target.Rate
	case target.Rate > c.cur:
		step := math.Max(c.cur, target.Rate) * ramp
		c.cur = math.Min(target.Rate, c.cur+step)
	}
	if c.cur < 0 {
		c.cur = 0
	}
	plan := target
	plan.Rate = c.cur
	if plan.Rate == 0 {
		plan.Workers = 0
	} else {
		w := int(math.Ceil(plan.Rate * bud.BatchSec))
		if w > bud.Conns() {
			w = bud.Conns()
		}
		if w < 1 {
			w = 1
		}
		plan.Workers = w
	}
	plan.RowsPerS = plan.Rate * float64(batch)
	return plan, nil
}

// Rate 返回当前速率。
func (c *Controller) Rate() float64 { return c.cur }

// ShardRates 把总速率按分片行数切成每分片速率。
// 权重取 行数^-soft（soft∈(0,1]）：行数越大绝对速率越低，小分片可以更快。
// 归一后合计等于 total。soft=0.25 时，4 倍大的分片只拿 1/5.65 的每行速率，
// 完成时间因此约为行数^(1+soft)，大分片明显更晚——MinTotalRate 会把最大分片
// 作为窗口约束，所以调大 soft 会抬高窗口下限，分片大小差距越大越明显。
func ShardRates(total float64, rows []int, soft float64) ([]float64, error) {
	if total <= 0 || soft <= 0 || soft > 1 || len(rows) == 0 {
		return nil, model.ErrBadOption
	}
	w := make([]float64, len(rows))
	sum := 0.0
	for i, n := range rows {
		if n <= 0 {
			return nil, model.ErrBadOption
		}
		w[i] = math.Pow(float64(n), -soft)
		sum += w[i]
	}
	out := make([]float64, len(rows))
	for i := range w {
		out[i] = total * w[i] / sum
	}
	return out, nil
}

// MinTotalRate 求满足窗口的最小总速率。
// 分片按 ShardRates 分速率后，每个分片都必须在可用时间内扫完，
// 取“所需总速率”最大的分片作为约束。slack 是窗口收尾余量比例。
func MinTotalRate(rows []int, batch, windowSec int, slack, soft float64) (float64, error) {
	if batch <= 0 || windowSec <= 0 || slack < 0 || slack >= 1 {
		return 0, model.ErrBadOption
	}
	rates, err := ShardRates(1, rows, soft)
	if err != nil {
		return 0, err
	}
	usable := float64(windowSec) * (1 - slack)
	need := 0.0
	for i, n := range rows {
		batches := float64(n) / float64(batch)
		t := batches / (rates[i] * usable)
		if t > need {
			need = t
		}
	}
	return need, nil
}

// FinishTimes 返回各分片按给定总速率扫完所需时间。
func FinishTimes(rows []int, batch int, total float64, soft float64) ([]time.Duration, error) {
	rates, err := ShardRates(total, rows, soft)
	if err != nil {
		return nil, err
	}
	return finishWith(rows, batch, rates)
}

func finishWith(rows []int, batch int, rates []float64) ([]time.Duration, error) {
	if batch <= 0 || len(rows) != len(rates) {
		return nil, model.ErrBadOption
	}
	out := make([]time.Duration, len(rows))
	for i := range rows {
		if rows[i] <= 0 || rates[i] <= 0 {
			return nil, model.ErrBadOption
		}
		secs := (float64(rows[i]) / float64(batch)) / rates[i]
		out[i] = time.Duration(secs * float64(time.Second))
	}
	return out, nil
}

// Slowest 返回整体完成时间，即最慢分片的完成时间。
func Slowest(rows []int, batch int, total float64, soft float64) (time.Duration, error) {
	ts, err := FinishTimes(rows, batch, total, soft)
	if err != nil {
		return 0, err
	}
	var max time.Duration
	for _, t := range ts {
		if t > max {
			max = t
		}
	}
	return max, nil
}

// TimeoutRate 是线上超时的容量模型。
// onlineErlang 是线上查询的连接当量（QPS×单查询占用秒数）。
// 回填占用 backfillConns 后，线上只剩 pool-backfillConns 个连接当量，
// 超时占比取无法被容量覆盖的那部分需求：max(0, 1-可用/需求)。
// 这是一个保守的容量近似，用于比较两版方案，不替代线上实测。
func TimeoutRate(pool, backfillConns int, onlineErlang float64) float64 {
	if pool <= 0 || backfillConns < 0 || onlineErlang < 0 {
		return 0
	}
	avail := pool - backfillConns
	if avail <= 0 {
		return 1
	}
	if onlineErlang <= 0 {
		return 0
	}
	if onlineErlang <= float64(avail) {
		return 0
	}
	return 1 - float64(avail)/onlineErlang
}

// CalibrateLoad 由一次观测反推线上连接当量。
// 例如池 40、不限速回填占 16、实测超时 22%，则线上需求为 24/(1-0.22)=30.77。
func CalibrateLoad(pool, backfillConns int, observed float64) (float64, error) {
	if pool <= 0 || backfillConns < 0 || backfillConns >= pool || observed < 0 || observed >= 1 {
		return 0, model.ErrBadOption
	}
	return float64(pool-backfillConns) / (1 - observed), nil
}
