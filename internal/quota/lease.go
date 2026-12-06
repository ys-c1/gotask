// 借调租约与回收时机条件集合。
//
// 事故回顾：批量组（borrower）借走实时组（lender）一半配额，批量作业回调
// “结束”时回收立即触发，但批量 worker 仍持有借入额度；旧 Reclaim 只有一个
// 调用方传入的 stillRunning 布尔与 Used-Limit 钳制，既没有借调台账（方向/
// 金额靠调用方），也没有租约到期路径——借入方卡死时额度永久外流。
//
// 本文件把“什么时候可以回收”显式化为条件集合 R：
//
//	R0 台账有效：存在唯一 Loan 且 State==Active，回收量不超过未结金额（幂等）。
//	R1 时机谓词：C_idle ∨ C_lease，二者满足其一即可：
//	     C_idle  = Loan.InFlight == 0
//	               （借入方在“本笔借调”上的额度占用已全部释放；
//	                以额度占用为准，不以作业完成回调为准）
//	     C_lease = now >= Loan.Deadline = GrantedAt + TTL
//	               （租约到期；无需借入方空闲，强制回收）
//	R2 方向绑定：按 Borrow 时钉死的 (From, To, Amount) 原方向冲正，
//	     From.Used -= n；To.Limit -= n（与 TryBorrow 的分录严格相反）。
//	R3 强制收尾：C_lease 触发时即使 InFlight>0 也全额冲正，Loan 置
//	     ExpiredForce；终态 Loan 拒绝新的 Acquire，额度立即回到出借组。
package quota

import (
	"errors"
	"fmt"

	"gotask/internal/model"
)

// ErrLoanNotActive 表示借调已结清或已被强制回收，不能再记账/回收。
var ErrLoanNotActive = errors.New("借调已终结")

// LoanState 是借调生命周期状态。
type LoanState string

const (
	// LoanActive 借调有效，等待回收条件成立。
	LoanActive LoanState = "active"
	// LoanReclaimed 借入方空闲（C_idle），正常全额归还。
	LoanReclaimed LoanState = "reclaimed"
	// LoanExpiredForce 租约到期（C_lease），强制回收（借入方可能仍在占用）。
	LoanExpiredForce LoanState = "expired_force"
)

// ReclaimReason 标注本次回收由条件集合中的哪一条触发。
type ReclaimReason string

const (
	// ReasonIdle 对应 C_idle：借入方在该笔借调上的在途占用归零。
	ReasonIdle ReclaimReason = "borrower_idle"
	// ReasonLeaseExpired 对应 C_lease：租约到期，强制回收。
	ReasonLeaseExpired ReclaimReason = "lease_expired"
)

// Loan 是一笔带租约的借调记录。所有时间单位与调用方时钟一致（本仓库用 int tick）。
type Loan struct {
	ID        string
	From      string // 出借组（事故中的实时组）
	To        string // 借入组（事故中的批量组）
	Amount    int    // 实际成交借调量（TryBorrow 可能按空闲额度截断）
	Returned  int    // 已归还量
	GrantedAt int    // 借出时刻
	TTL       int    // 租约长度（tick），必须 > 0
	Deadline  int    // = GrantedAt + TTL；now >= Deadline 即到期
	InFlight  int    // 借入方在本笔借调上仍持有的额度（Acquire/Release 记账）
	State     LoanState
	ForceAt   int // 强制回收时刻；未强收为 0
}

// Outstanding 返回尚未归还的额度。
func (l *Loan) Outstanding() int { return l.Amount - l.Returned }

// Idle 是条件 C_idle：借入方在本笔借调上没有在途占用。
func (l *Loan) Idle() bool { return l.InFlight <= 0 }

// Expired 是条件 C_lease：租约已到截止点（边界取 >=，到期当 tick 即可强收）。
func (l *Loan) Expired(now int) bool { return l.TTL > 0 && now >= l.Deadline }

// CanReclaim 计算回收时机条件集合的 R1 谓词。
// 返回触发原因；ok=false 表示 R1 不成立（借入方仍在使用且租约未到期），应继续等待。
// R0（State==Active）由调用方/Manager 保证；对终态 Loan 调用返回 ok=false。
func (l *Loan) CanReclaim(now int) (ReclaimReason, bool) {
	if l.State != LoanActive {
		return "", false
	}
	if l.Idle() {
		return ReasonIdle, true
	}
	if l.Expired(now) {
		return ReasonLeaseExpired, true
	}
	return "", false
}

// ReclaimResult 是一次回收动作的结果；Amount=0 且 Reason="" 表示条件未满足、本次顺延。
type ReclaimResult struct {
	LoanID     string
	Now        int
	Amount     int
	Reason     ReclaimReason
	Forced     bool
	State      LoanState
	InFlightAt int // 回收瞬间借入方仍持有的额度（强制回收时 >0 即说明是卡死强收）
	Deferred   bool
}

// Manager 持有分组台账与全部借调记录，是回收时序的唯一驱动者。
type Manager struct {
	Groups map[string]*Group
	loans  map[string]*Loan
	order  []string // 借调登记顺序，保证 Sweep 结果确定可复算
}

// NewManager 基于既有分组台账建立借调管理器。
func NewManager(groups map[string]*Group) *Manager {
	return &Manager{Groups: groups, loans: map[string]*Loan{}}
}

// Loan 返回借调记录（测试/观测用）。
func (m *Manager) Loan(id string) (*Loan, bool) {
	l, ok := m.loans[id]
	return l, ok
}

// Loans 返回按登记顺序排列的全部借调。
func (m *Manager) Loans() []*Loan {
	out := make([]*Loan, 0, len(m.order))
	for _, id := range m.order {
		out = append(out, m.loans[id])
	}
	return out
}

// Borrow 登记一笔带租约的借调，并按 TryBorrow 同口径记账。
// ttl 必须为正：没有到期点就没有 C_lease，借入方卡死时额度将永久外流。
func (m *Manager) Borrow(id, from, to string, amount, ttl, now int) (*Loan, error) {
	if id == "" {
		return nil, fmt.Errorf("借调 id 为空: %w", model.ErrBadOption)
	}
	if _, dup := m.loans[id]; dup {
		return nil, fmt.Errorf("借调 %s 已存在: %w", id, model.ErrBadOption)
	}
	if ttl <= 0 {
		return nil, fmt.Errorf("借调 %s 的租约 TTL 必须为正: %w", id, model.ErrBadOption)
	}
	n, err := TryBorrow(m.Groups, from, to, amount)
	if err != nil {
		return nil, err
	}
	if n <= 0 {
		return nil, fmt.Errorf("借调 %s 无可借空闲额度: %w", id, model.ErrBadOption)
	}
	l := &Loan{
		ID:        id,
		From:      from,
		To:        to,
		Amount:    n,
		GrantedAt: now,
		TTL:       ttl,
		Deadline:  now + ttl,
		State:     LoanActive,
	}
	m.loans[id] = l
	m.order = append(m.order, id)
	return l, nil
}

// Acquire 记录借入方在本笔借调上占用了 n 个额度（worker 拿到借入 token 时调用）。
// 终态借调拒绝新占用——强制回收后借入方不得再使用已收回的额度。
func (m *Manager) Acquire(loanID string, n int) error {
	l, ok := m.loans[loanID]
	if !ok {
		return fmt.Errorf("借调 %s 不存在: %w", loanID, model.ErrBadOption)
	}
	if n <= 0 {
		return fmt.Errorf("占用量必须为正: %w", model.ErrBadOption)
	}
	if l.State != LoanActive {
		return fmt.Errorf("借调 %s 已终结(%s): %w", loanID, l.State, ErrLoanNotActive)
	}
	l.InFlight += n
	return nil
}

// Release 记录借入方释放了 n 个借调额度（worker 归还 token 时调用）。
// 释放全部在途后 C_idle 成立，下一次 ReclaimIfDue/Sweep 即正常回收。
func (m *Manager) Release(loanID string, n int) error {
	l, ok := m.loans[loanID]
	if !ok {
		return fmt.Errorf("借调 %s 不存在: %w", loanID, model.ErrBadOption)
	}
	if n <= 0 {
		return fmt.Errorf("释放量必须为正: %w", model.ErrBadOption)
	}
	if n > l.InFlight {
		return fmt.Errorf("释放 %d 超过在途 %d: %w", n, l.InFlight, model.ErrBadOption)
	}
	l.InFlight -= n
	return nil
}

// ReclaimIfDue 按条件集合 R 评估单笔借调：
//   - R0 不满足（不存在/已终结）：返回 nil, nil（幂等无操作，绝不重复冲正）；
//   - R1 不满足（仍在用且未到期）：返回 Deferred 结果，台账不变；
//   - R1 满足：按 R2 原方向全额冲正未结金额，并按 R3 落终态。
func (m *Manager) ReclaimIfDue(id string, now int) (*ReclaimResult, error) {
	l, ok := m.loans[id]
	if !ok {
		return nil, fmt.Errorf("借调 %s 不存在: %w", id, model.ErrBadOption)
	}
	if l.State != LoanActive {
		return nil, nil
	}
	reason, ok := l.CanReclaim(now)
	if !ok {
		return &ReclaimResult{LoanID: id, Now: now, State: l.State, Deferred: true}, nil
	}
	return m.execute(l, now, reason), nil
}

// Sweep 是回收时序的周期驱动：对全部 Active 借调按登记顺序评估一次。
// 空闲借调走 C_idle 正常归还；到期借调走 C_lease 强制回收。
// 返回所有“实际发生回收”的结果（顺延的不计入），顺序确定。
func (m *Manager) Sweep(now int) []*ReclaimResult {
	var acted []*ReclaimResult
	for _, id := range m.order {
		l := m.loans[id]
		if l.State != LoanActive {
			continue
		}
		reason, ok := l.CanReclaim(now)
		if !ok {
			continue
		}
		acted = append(acted, m.execute(l, now, reason))
	}
	return acted
}

// ReclaimExpired 只处理租约到期的借调（强制回收入口），返回强收结果。
func (m *Manager) ReclaimExpired(now int) []*ReclaimResult {
	var forced []*ReclaimResult
	for _, id := range m.order {
		l := m.loans[id]
		if l.State != LoanActive || !l.Expired(now) {
			continue
		}
		reason, _ := l.CanReclaim(now) // 到期必满足 R1
		r := m.execute(l, now, reason)
		forced = append(forced, r)
	}
	return forced
}

func (m *Manager) execute(l *Loan, now int, reason ReclaimReason) *ReclaimResult {
	n := l.Outstanding()
	f := m.Groups[l.From]
	t := m.Groups[l.To]
	// R2：与 TryBorrow 的分录 (f.Used += n; t.Limit += n) 严格相反。
	f.Used -= n
	t.Limit -= n

	l.Returned += n
	inFlight := l.InFlight
	forced := reason == ReasonLeaseExpired
	if forced {
		l.State = LoanExpiredForce
		l.ForceAt = now
	} else {
		l.State = LoanReclaimed
	}
	return &ReclaimResult{
		LoanID:     l.ID,
		Now:        now,
		Amount:     n,
		Reason:     reason,
		Forced:     forced,
		State:      l.State,
		InFlightAt: inFlight,
	}
}

// Admit 在组上限内占用 need 个额度；容量不足返回 false 且台账不变（即“打回/限流”）。
func Admit(g *Group, need int) bool {
	if g == nil || need <= 0 {
		return false
	}
	if g.Used+need > g.Limit {
		return false
	}
	g.Used += need
	return true
}

// ReleaseUsed 释放组内已占用额度，钳制到不为负。
func ReleaseUsed(g *Group, need int) {
	if g == nil || need <= 0 {
		return
	}
	g.Used -= need
	if g.Used < 0 {
		g.Used = 0
	}
}

// Free 返回组当前空闲额度。
func Free(g *Group) int {
	if g == nil {
		return 0
	}
	return g.Limit - g.Used
}
