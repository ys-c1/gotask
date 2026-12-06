package quota

import (
	"errors"
	"testing"

	"gotask/internal/model"
)

// newIncidentGroups 复刻事故台账：实时组 rt 上限 40（其中 10 个被长驻实时任务占用），
// 批量组 batch 上限 100。借调 20 = 实时组上限的一半。
func newIncidentGroups() map[string]*Group {
	return map[string]*Group{
		"rt":    {Name: "rt", Limit: 40, Used: 10},
		"batch": {Name: "batch", Limit: 100, Used: 0},
	}
}

func TestBorrowLeaseBooksTransfer(t *testing.T) {
	g := newIncidentGroups()
	m := NewManager(g)
	l, err := m.Borrow("loan-1", "rt", "batch", 20, 60, 0)
	if err != nil {
		t.Fatalf("借调失败: %v", err)
	}
	if l.Amount != 20 || l.Deadline != 60 || l.State != LoanActive {
		t.Fatalf("租约记录错误: %+v", l)
	}
	// 与 TryBorrow 同口径：出借组 Used 增加借调量（额度被借调占用/抽走），
	// 借入组 Limit 增加借调量。
	if g["rt"].Used != 30 || g["batch"].Limit != 120 {
		t.Fatalf("借调分录错误: rt.Used=%d batch.Limit=%d", g["rt"].Used, g["batch"].Limit)
	}
	if Free(g["rt"]) != 10 {
		t.Fatalf("借调后 rt 空闲应为 10，实为 %d", Free(g["rt"]))
	}
}

func TestBorrowRejectsNonPositiveTTL(t *testing.T) {
	m := NewManager(newIncidentGroups())
	if _, err := m.Borrow("l", "rt", "batch", 20, 0, 0); err == nil {
		t.Fatal("TTL<=0 的借调必须被拒绝（否则没有到期强制回收）")
	}
	if _, err := m.Borrow("l", "rt", "batch", 20, -1, 0); err == nil {
		t.Fatal("负 TTL 必须被拒绝")
	}
}

// 条件集合 R1：借入方仍在使用且租约未到期 -> 必须顺延，台账不变。
func TestReclaimDeferredWhileBorrowerBusyAndLeaseAlive(t *testing.T) {
	g := newIncidentGroups()
	m := NewManager(g)
	l, _ := m.Borrow("loan-1", "rt", "batch", 20, 60, 0)
	if err := m.Acquire("loan-1", 20); err != nil { // 批量 worker 仍持有借入额度
		t.Fatal(err)
	}
	r, err := m.ReclaimIfDue("loan-1", 20) // 批量作业回调完成的时刻
	if err != nil {
		t.Fatal(err)
	}
	if r.Deferred != true || r.Amount != 0 || r.Reason != "" {
		t.Fatalf("条件缺失(忙且未到期)应顺延: %+v", r)
	}
	if l.State != LoanActive {
		t.Fatalf("顺延时借调应仍 Active: %s", l.State)
	}
	if g["rt"].Used != 30 || g["batch"].Limit != 120 {
		t.Fatalf("顺延不得改动台账: rt.Used=%d batch.Limit=%d", g["rt"].Used, g["batch"].Limit)
	}
}

// C_idle：借入方全部释放 -> 立即正常回收，按原方向全额冲正，台账回到借前。
func TestReclaimOnBorrowerIdle(t *testing.T) {
	g := newIncidentGroups()
	m := NewManager(g)
	l, _ := m.Borrow("loan-1", "rt", "batch", 20, 60, 0)
	_ = m.Acquire("loan-1", 20)
	_ = m.Release("loan-1", 12)
	_ = m.Release("loan-1", 8) // InFlight 归零 = 真正空闲（晚于作业回调）

	r, err := m.ReclaimIfDue("loan-1", 25)
	if err != nil {
		t.Fatal(err)
	}
	if r.Amount != 20 || r.Reason != ReasonIdle || r.Forced {
		t.Fatalf("空闲回收结果错误: %+v", r)
	}
	if l.State != LoanReclaimed || l.Returned != 20 {
		t.Fatalf("借调应结清: state=%s returned=%d", l.State, l.Returned)
	}
	if g["rt"].Used != 10 || g["batch"].Limit != 100 {
		t.Fatalf("回收后台账应回到借前: rt.Used=%d (want 10) batch.Limit=%d (want 100)",
			g["rt"].Used, g["batch"].Limit)
	}
	// 幂等：再次回收是 no-op，绝不重复冲正。
	r2, err := m.ReclaimIfDue("loan-1", 26)
	if err != nil {
		t.Fatal(err)
	}
	if r2 != nil {
		t.Fatalf("终态借调重复回收应返回 nil，实为 %+v", r2)
	}
	if g["rt"].Used != 10 || g["batch"].Limit != 100 {
		t.Fatal("重复回收破坏了台账")
	}
}

// C_lease：借入方卡死（永不 Release），租约到期必须强制全额回收，额度不永久外流。
func TestLeaseExpiryForcesReclaimWhenBorrowerStuck(t *testing.T) {
	g := newIncidentGroups()
	m := NewManager(g)
	l, _ := m.Borrow("loan-stuck", "rt", "batch", 20, 30, 0)
	_ = m.Acquire("loan-stuck", 20) // 批量 worker 卡死，占用永不释放

	// 到期前一个 tick：仍顺延。
	if r, _ := m.ReclaimIfDue("loan-stuck", 29); !r.Deferred {
		t.Fatalf("到期前应顺延: %+v", r)
	}
	// 到期当 tick（边界 >=）：强制回收，即使 InFlight=20。
	acted := m.Sweep(30)
	if len(acted) != 1 {
		t.Fatalf("Sweep 应回收 1 笔，实为 %d", len(acted))
	}
	r := acted[0]
	if r.Reason != ReasonLeaseExpired || !r.Forced || r.Amount != 20 || r.InFlightAt != 20 {
		t.Fatalf("到期强制回收结果错误: %+v", r)
	}
	if l.State != LoanExpiredForce || l.ForceAt != 30 {
		t.Fatalf("借调应落 ExpiredForce@30: %+v", l)
	}
	// 出借组实时额度立即恢复到借前水平——没有永久外流。
	if g["rt"].Used != 10 {
		t.Fatalf("强收后 rt.Used 应恢复 10，实为 %d（额度外流）", g["rt"].Used)
	}
	if Free(g["rt"]) != 30 {
		t.Fatalf("强收后 rt 空闲应为 30，实为 %d", Free(g["rt"]))
	}
	// 终态借调拒绝新占用，也不会被二次回收。
	if err := m.Acquire("loan-stuck", 1); err == nil {
		t.Fatal("强制回收后不应再允许 Acquire")
	}
	if rs := m.Sweep(31); len(rs) != 0 {
		t.Fatalf("终态借调不应再次被 Sweep 回收: %+v", rs)
	}
}

// 到期与空闲同时成立时，优先记为空闲正常归还（语义上更温和）。
func TestIdleAtDeadlinePrefersIdleReason(t *testing.T) {
	g := newIncidentGroups()
	m := NewManager(g)
	l, _ := m.Borrow("loan-1", "rt", "batch", 20, 30, 0)
	r := m.Sweep(30)[0]
	if r.Reason != ReasonIdle || r.Forced {
		t.Fatalf("空闲且到期应按 C_idle 正常回收: %+v", r)
	}
	if l.State != LoanReclaimed {
		t.Fatalf("应为 Reclaimed，实为 %s", l.State)
	}
}

// Sweep 一次驱动多笔借调：空闲的正常还、到期的强制还，顺序确定。
func TestSweepMixedLoans(t *testing.T) {
	g := newIncidentGroups()
	m := NewManager(g)
	_, _ = m.Borrow("free-loan", "rt", "batch", 10, 100, 0)
	stuck, _ := m.Borrow("stuck-loan", "rt", "batch", 10, 5, 0)
	_ = m.Acquire("stuck-loan", 10)
	// free-loan 没有 Acquire => InFlight=0 => 空闲。
	acted := m.Sweep(5)
	if len(acted) != 2 {
		t.Fatalf("两笔都应在 t=5 满足条件，实为 %d", len(acted))
	}
	if acted[0].LoanID != "free-loan" || acted[0].Reason != ReasonIdle {
		t.Fatalf("登记顺序首笔应为空闲正常回收: %+v", acted[0])
	}
	if acted[1].LoanID != "stuck-loan" || acted[1].Reason != ReasonLeaseExpired || !acted[1].Forced {
		t.Fatalf("第二笔应为到期强收: %+v", acted[1])
	}
	if stuck.State != LoanExpiredForce {
		t.Fatal("卡死借调应为 ExpiredForce")
	}
	// 台账守恒：两笔冲正后 rt.Used 回到初始 10。
	if g["rt"].Used != 10 || g["batch"].Limit != 100 {
		t.Fatalf("全部回收后台账应还原: rt.Used=%d batch.Limit=%d", g["rt"].Used, g["batch"].Limit)
	}
}

// 任意借调/回收序列下，两组“总空闲”守恒：借调只是在组间转移容量。
func TestLedgerConservation(t *testing.T) {
	g := map[string]*Group{
		"rt":    {Name: "rt", Limit: 50, Used: 20},
		"batch": {Name: "batch", Limit: 80, Used: 30},
	}
	m := NewManager(g)
	before := Free(g["rt"]) + Free(g["batch"])
	l1, err := m.Borrow("l1", "rt", "batch", 15, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = m.Acquire("l1", 15)
	l2, err := m.Borrow("l2", "batch", "rt", 10, 20, 1) // 反向借调也成立
	if err != nil {
		t.Fatal(err)
	}
	_ = m.Acquire("l2", 10)
	if got := Free(g["rt"]) + Free(g["batch"]); got != before {
		t.Fatalf("借调不应改变总空闲: before=%d after=%d", before, got)
	}
	_ = m.Release("l1", 15)
	m.Sweep(10) // l1 空闲回收；l2 在 t=10 时 deadline=21 未到期且忙 -> 顺延
	if got := Free(g["rt"]) + Free(g["batch"]); got != before {
		t.Fatalf("回收 l1 后总空闲应守恒: before=%d got=%d", before, got)
	}
	m.Sweep(21) // l2 到期强收
	if got := Free(g["rt"]) + Free(g["batch"]); got != before {
		t.Fatalf("全部回收后总空闲应守恒: before=%d got=%d", before, got)
	}
	if l1.State != LoanReclaimed || l2.State != LoanExpiredForce {
		t.Fatalf("终态错误: l1=%s l2=%s", l1.State, l2.State)
	}
}

func TestAdmitRejectsWhenFull(t *testing.T) {
	g := &Group{Name: "rt", Limit: 2, Used: 2}
	if Admit(g, 1) {
		t.Fatal("满额时 Admit 必须返回 false（打回）")
	}
	g2 := &Group{Name: "rt", Limit: 3, Used: 2}
	if !Admit(g2, 1) || g2.Used != 3 {
		t.Fatal("有空额时 Admit 应成功并记账")
	}
	if Admit(g2, 1) {
		t.Fatal("到顶后必须打回")
	}
	ReleaseUsed(g2, 1)
	if g2.Used != 2 || !Admit(g2, 1) {
		t.Fatal("释放后应重新可 admit")
	}
}

func TestManagerBorrowBadArgs(t *testing.T) {
	m := NewManager(map[string]*Group{"rt": {Name: "rt", Limit: 1, Used: 0}})
	if _, err := m.Borrow("", "rt", "rt", 1, 10, 0); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("空 id 应包装 ErrBadOption，实为 %v", err)
	}
	if _, err := m.Borrow("x", "nope", "rt", 1, 10, 0); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("不存在的组应返回 ErrBadOption，实为 %v", err)
	}
	// rt 已满：TryBorrow 截断为 0，Manager 必须报错而不是登记一笔 0 额借调。
	full := NewManager(map[string]*Group{"rt": {Name: "rt", Limit: 1, Used: 1}, "b": {Name: "b", Limit: 10, Used: 0}})
	if _, err := full.Borrow("y", "rt", "b", 1, 10, 0); err == nil {
		t.Fatal("出借组无空闲时 Borrow 必须报错")
	}
}
