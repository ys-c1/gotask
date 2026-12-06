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

// ErrBudgeted 表示预算耗尽的错误。
var ErrBudgeted = model.ErrBudget
