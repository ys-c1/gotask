// Package priority 实现带老化（aging）与上限（cap/ceiling）的优先级队列，
// 以及饥饿检测监控。
//
// 背景：调度若只按固定基础优先级取值，只要高优队列持续有货，低优任务的
// 等待时长就没有上界（饥饿）。本包用线性老化让等待中的任务有效优先级随
// 等待时间上升：
//
//	effective(now) = base + min(Rate*waited, MaxBoost)
//	effective     = min(effective, Ceiling)            // Ceiling>0 时
//
// Rate 即老化系数 α（优先级分值/秒）；MaxBoost 与 Ceiling 是两道“老化上限”，
// 保证被老化抬高的任务不会无限反超高优档位。同分时按入队时刻、入队序号
// （FIFO）裁决，避免同优先级内饿死。
package priority

import "gotask/internal/model"

// Item 是进入老化优先级队列的任务。
type Item struct {
	ID         string // 任务标识
	Class      string // 监控分组，如 "high" / "low"（可为空）
	Priority   int    // 固定基础优先级，越大越紧急（与 event.Rule.Priority 约定一致）
	EnqueuedAt int    // 入队时刻，单位与 now 一致（秒）
	Seq        int    // 入队序号，由 Queue 分配；同分时先入队者优先
}

// Config 是老化调度参数。
type Config struct {
	// Rate 是老化系数 α：每等待 1 秒，有效优先级增加 Rate 个分值。
	// Rate<=0 表示关闭老化，退化为固定优先级。
	Rate float64

	// MaxBoost 是老化增量的硬上限 B（分值）：
	// boost = min(Rate*waited, MaxBoost)。
	// MaxBoost<=0 表示不限制增量（此时建议设置 Ceiling）。
	MaxBoost float64

	// Ceiling 是有效优先级的绝对天花板；Score 永不超过该值。
	// Ceiling>0 生效。把 Ceiling 设为最高基础优先级（如高优档 10）时，
	// 低优任务最多被“抬到”高优档位，不能凭老化分反超高优。
	Ceiling float64
}

// Validate 检查参数是否合法。
func (c Config) Validate() error {
	if c.Rate < 0 || c.MaxBoost < 0 || c.Ceiling < 0 {
		return model.ErrBadOption
	}
	return nil
}

// Score 返回任务在 now 时刻的有效优先级。waited 为已等待秒数。
func (c Config) Score(base, waited int) float64 {
	if waited < 0 {
		waited = 0
	}
	boost := c.Rate * float64(waited)
	if c.MaxBoost > 0 && boost > c.MaxBoost {
		boost = c.MaxBoost
	}
	s := float64(base) + boost
	if c.Ceiling > 0 && s > c.Ceiling {
		s = c.Ceiling
	}
	return s
}

// Queue 是带老化的优先级队列。
//
// 选择发生在决策时刻 now：每次 Pop/Peek/Pick 都按当时的老化分重新计算，
// 因此不需要维护随时间变化的堆键。队列内部用切片线性扫描，语义简单确定；
// 与仓库其他包一致，Queue 不是并发安全的，多 goroutine 使用需调用方加锁。
type Queue struct {
	cfg   Config
	items []*Item
	seq   int
}

// New 建队列。
func New(cfg Config) *Queue {
	return &Queue{cfg: cfg}
}

// Config 返回队列配置。
func (q *Queue) Config() Config { return q.cfg }

// Push 入队。会覆盖 Item.Seq 为队列内单调序号。
func (q *Queue) Push(it Item) *Item {
	q.seq++
	it.Seq = q.seq
	p := &it
	q.items = append(q.items, p)
	return p
}

// Len 返回队列长度。
func (q *Queue) Len() int { return len(q.items) }

// Items 返回队列快照（值拷贝），供监控扫描。
func (q *Queue) Items() []Item {
	out := make([]Item, len(q.items))
	for i, it := range q.items {
		out[i] = *it
	}
	return out
}

// scoreOf 计算队列内任务在 now 的得分。
func (q *Queue) scoreOf(it *Item, now int) float64 {
	return q.cfg.Score(it.Priority, now-it.EnqueuedAt)
}

// better 报告候选 a 是否应排在当前最优 b 之前：分高者优先；
// 分相同则入队更早（EnqueuedAt 小），再相同则 Seq 小。
func (q *Queue) better(a, b *Item, now int) bool {
	sa, sb := q.scoreOf(a, now), q.scoreOf(b, now)
	const eps = 1e-9
	if sa > sb+eps {
		return true
	}
	if sb > sa+eps {
		return false
	}
	if a.EnqueuedAt != b.EnqueuedAt {
		return a.EnqueuedAt < b.EnqueuedAt
	}
	return a.Seq < b.Seq
}

// Pick 返回 now 时刻应选任务的下标；空队列返回 -1。
func (q *Queue) Pick(now int) int {
	if len(q.items) == 0 {
		return -1
	}
	best := 0
	for i := 1; i < len(q.items); i++ {
		if q.better(q.items[i], q.items[best], now) {
			best = i
		}
	}
	return best
}

// Peek 返回 now 时刻得分最高的任务但不移除；空队列返回 nil。
func (q *Queue) Peek(now int) *Item {
	i := q.Pick(now)
	if i < 0 {
		return nil
	}
	return q.items[i]
}

// Pop 选出并移除 now 时刻得分最高的任务；空队列返回 nil。
func (q *Queue) Pop(now int) *Item {
	i := q.Pick(now)
	if i < 0 {
		return nil
	}
	it := q.items[i]
	q.items = append(q.items[:i], q.items[i+1:]...)
	return it
}
