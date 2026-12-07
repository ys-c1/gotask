package replay

import "fmt"

// Ledger 是一次模拟对账台账，统计重放过程中实际落库与重复写入的条数。
type Ledger struct {
	// landed 是最终落库的唯一记录，键为幂等键。
	landed map[string]struct{}
	// BlindDupes 是无标记重放产生的重复落库条数（同一记录被反复写入）。
	BlindDupes int
	// Blocked 是有标记重放被幂等键折叠、未再次落库的重复尝试条数。
	Blocked int
	// BlindAttempts 是无标记版本的总写入尝试次数（含重复）。
	BlindAttempts int
	// KeyedAttempts 是有标记版本的总写入尝试次数（含被折叠的）。
	KeyedAttempts int
}

// NewLedger 建空台账。
func NewLedger() *Ledger {
	return &Ledger{landed: map[string]struct{}{}}
}

// BlindWrite 模拟无标记队列的一次写入：不查键，每次尝试都真实落库。
// 返回本次写入是否与已有记录重复。
func (l *Ledger) BlindWrite(idemKey string) bool {
	l.BlindAttempts++
	_, dup := l.landed[idemKey]
	l.landed[idemKey] = struct{}{}
	if dup {
		l.BlindDupes++
	}
	return dup
}

// KeyedWrite 模拟有标记队列的一次写入：凭幂等键去重，重复尝试被折叠不落库。
// 返回是否被折叠（true 表示拦下一重复写）。
func (l *Ledger) KeyedWrite(idemKey string) bool {
	l.KeyedAttempts++
	if _, ok := l.landed[idemKey]; ok {
		l.Blocked++
		return true
	}
	l.landed[idemKey] = struct{}{}
	return false
}

// Landed 返回落库的唯一记录条数（下游对账应以它为准）。
func (l *Ledger) Landed() int { return len(l.landed) }

// DupRatio 返回无标记版本重复写入占比（BlindDupes / BlindAttempts）。
func (l *Ledger) DupRatio() float64 {
	if l.BlindAttempts == 0 {
		return 0
	}
	return float64(l.BlindDupes) / float64(l.BlindAttempts)
}

// Diff 返回两版重复写入条数差值：无标记盲写重复数减去有标记被拦截数。
// 标记生效时该值应等于 BlindDupes（有标记版本重复落库为 0）。
func (l *Ledger) Diff() int { return l.BlindDupes - l.Blocked }

// BlindString 输出无标记版本的对账结论。
func (l *Ledger) BlindString() string {
	return fmt.Sprintf(
		"盲写尝试=%d 重复落库=%d 占比=%.1f%% 唯一落库=%d",
		l.BlindAttempts, l.BlindDupes, l.DupRatio()*100, l.Landed(),
	)
}

// MarkedString 输出有标记版本的对账结论。
func (l *Ledger) MarkedString() string {
	return fmt.Sprintf(
		"写入尝试=%d 折叠拦截=%d 重复落库=%d 唯一落库=%d",
		l.KeyedAttempts, l.Blocked, l.BlindDupes, l.Landed(),
	)
}
