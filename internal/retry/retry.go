// Package retry 做退避计划与预算控制。
package retry

import "gotask/internal/model"

// Recoverable 判断错误是否可重试。
type Recoverable func(err error) bool

// Budget 限制总重试次数，防止风暴。
type Budget struct {
	Left int
}

// NewBudget 建预算。
func NewBudget(n int) *Budget { return &Budget{Left: n} }

// Take 消耗一次预算，用尽返回 false。
func (b *Budget) Take() bool {
	if b.Left <= 0 {
		return false
	}
	b.Left--
	return true
}

// Delays 返回退避间隔序列（毫秒），上限为 capMS。
func Delays(times, baseMS, capMS int) []int {
	if times <= 0 || baseMS <= 0 {
		return nil
	}
	out := make([]int, 0, times)
	d := baseMS
	for i := 0; i < times; i++ {
		if capMS > 0 && d > capMS {
			d = capMS
		}
		out = append(out, d)
		d *= 2
	}
	return out
}

// ShouldRetry 结合可重试判定与预算决定是否再试。
func ShouldRetry(err error, ok Recoverable, b *Budget) bool {
	if err == nil || ok == nil || !ok(err) {
		return false
	}
	if b == nil {
		return false
	}
	if b.Left <= 0 {
		return false
	}
	return true
}

// Pools 按任务类型分池的重试预算：每类有独占池，另有一个共享溢出池。
// 独占池只服务本类型，批量类型耗尽自己的池后只能竞争共享池，
// 吃不掉重要类型的独占额度。
type Pools struct {
	own    map[string]*Budget
	shared *Budget
}

// NewPools 建分池预算，shared 为所有类型可竞争的共享溢出额度，可为 0。
func NewPools(shared int) *Pools {
	return &Pools{own: map[string]*Budget{}, shared: NewBudget(shared)}
}

// Add 为类型 typ 建独占池，额度 n。
func (p *Pools) Add(typ string, n int) error {
	if typ == "" || n < 0 {
		return model.ErrBadOption
	}
	if _, ok := p.own[typ]; ok {
		return model.ErrBadOption
	}
	p.own[typ] = NewBudget(n)
	return nil
}

// Take 为类型 typ 消耗一次重试预算：先扣独占池，再扣共享池；用尽返回 false。
func (p *Pools) Take(typ string) bool {
	if b, ok := p.own[typ]; ok && b.Take() {
		return true
	}
	if p.shared != nil {
		return p.shared.Take()
	}
	return false
}

// Left 返回类型 typ 的独占池剩余与共享池剩余。
func (p *Pools) Left(typ string) (own, shared int) {
	if b, ok := p.own[typ]; ok {
		own = b.Left
	}
	if p.shared != nil {
		shared = p.shared.Left
	}
	return own, shared
}

// ShouldRetryPool 结合可重试判定与分池预算决定是否再试（不消耗预算）。
func ShouldRetryPool(err error, ok Recoverable, p *Pools, typ string) bool {
	if err == nil || ok == nil || !ok(err) || p == nil {
		return false
	}
	if b, has := p.own[typ]; has && b.Left > 0 {
		return true
	}
	return p.shared != nil && p.shared.Left > 0
}

// ErrBudgeted 表示预算耗尽的错误。
var ErrBudgeted = model.ErrBudget
