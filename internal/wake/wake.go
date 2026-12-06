// Package wake 解决“任务在队列里等待外部回调”的唤醒幂等问题。
//
// 事故形态：任务挂在队列里等外部回调，外部至少一次投递把同一回调送来两次，
// 旧逻辑“收到即唤醒”，等待标记又没有去重，于是任务被并行唤醒两次、重复处理。
//
// 一次唤醒的幂等身份由三个字段共同确定：
//
//	CallbackID  回调标识：外部一次投递的唯一标识，负责压制重投副本
//	TaskID      任务号：回调要路由到哪一个任务
//	Attempt     尝试序号：同一任务的第几次尝试；重试是一次新的等待
//
// 三个字段各自的命名空间都可能发生复用（同一业务回调标识跨尝试/跨任务出现、
// 同一等待槽位收到多个不同回调标识），所以键必须是三元组，缺任何一段都会
// 在对照实验里产生误吞。去重表带 TTL：窗口内压制重复，过期后键可复用，
// 避免同一标识的后续回调被永久吞掉，也避免表无限增长。
package wake

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"gotask/internal/model"
)

// KeyField 是唤醒键包含的字段位，用于构造完整键或做“缺字段”消融。
type KeyField uint8

const (
	// FieldCallbackID 回调标识（投递幂等段）。
	FieldCallbackID KeyField = 1 << iota
	// FieldTaskID 任务号（路由段）。
	FieldTaskID
	// FieldAttempt 尝试序号（重试轮次段）。
	FieldAttempt
)

// AllFields 是完整唤醒键：回调标识 + 任务号 + 尝试序号，三者缺一不可。
const AllFields KeyField = FieldCallbackID | FieldTaskID | FieldAttempt

// Callback 是外部回调报文。
type Callback struct {
	// ID 回调标识：外部投递的唯一消息/事件号，必填。
	ID string
	// TaskID 任务号：本次唤醒的目标任务，必填。
	TaskID string
	// Attempt 尝试序号，从 1 开始；同一任务每次重试加 1，必填。
	Attempt int
	// At 回调发生时间（逻辑时钟或毫秒），与去重表 TTL 的单位一致。
	At int64
}

// Validate 校验唤醒判定所需的三个字段是否齐全。
func (c Callback) Validate() error {
	if c.ID == "" {
		return wrapBad("回调缺少回调标识 CallbackID")
	}
	if c.TaskID == "" {
		return wrapBad("回调 %q 缺少任务号 TaskID", c.ID)
	}
	if c.Attempt <= 0 {
		return wrapBad("回调 %q/%q 缺少尝试序号 Attempt（需 >=1）", c.ID, c.TaskID)
	}
	return nil
}

func wrapBad(format string, args ...any) error {
	return &badCallbackError{msg: fmt.Sprintf(format, args...)}
}

type badCallbackError struct{ msg string }

func (e *badCallbackError) Error() string { return e.msg }
func (e *badCallbackError) Unwrap() error { return model.ErrBadOption }

// Key 按 fields 选取字段生成确定性的唤醒键。
//
// 字符串段用 strconv.Quote 包裹、各段带 tag 并用 '|' 连接，
// 因此回调标识里即使出现分隔符或引号也不会造成键碰撞；
// 不同字段子集生成的键前缀不同，不会互相混淆。
// fields 为 0 时返回空串，表示“不构成键”（不应接去重表）。
func Key(c Callback, fields KeyField) string {
	var b strings.Builder
	if fields&FieldCallbackID != 0 {
		b.WriteString("cb=")
		b.WriteString(strconv.Quote(c.ID))
	}
	if fields&FieldTaskID != 0 {
		if b.Len() > 0 {
			b.WriteByte('|')
		}
		b.WriteString("task=")
		b.WriteString(strconv.Quote(c.TaskID))
	}
	if fields&FieldAttempt != 0 {
		if b.Len() > 0 {
			b.WriteByte('|')
		}
		b.WriteString("attempt=")
		b.WriteString(strconv.Itoa(c.Attempt))
	}
	return b.String()
}

// FullKey 返回三元组完整键。
func (c Callback) FullKey() string { return Key(c, AllFields) }

// Table 是带过期窗口的回调去重表，并发安全。
//
// 判定规则：键存在且 now-seenAt < ttl 时为重复；
// 否则视为首次（或窗口已过期后的复用），登记/刷新时间并放行。
// check-and-mark 在同一把锁内完成，并发的同键回调恰好一个被放行。
type Table struct {
	ttl  int64
	mu   sync.Mutex
	seen map[string]int64
}

// NewTable 建去重表，ttl 为去重窗口长度（与 now 同单位），必须为正。
func NewTable(ttl int64) (*Table, error) {
	if ttl <= 0 {
		return nil, model.ErrBadOption
	}
	return &Table{ttl: ttl, seen: make(map[string]int64)}, nil
}

// TTL 返回窗口长度。
func (t *Table) TTL() int64 { return t.ttl }

// Admit 原子地判定一条回调是否放行。
//
//	true  —— 窗口内首次见到该键（或旧条目已过期），调用方必须执行唤醒；
//	false —— TTL 窗口内的重复标识，必须丢弃，不得再次唤醒。
func (t *Table) Admit(key string, now int64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if at, ok := t.seen[key]; ok && now-at < t.ttl {
		return false
	}
	t.seen[key] = now
	return true
}

// Sweep 删除所有已过期条目（now-at >= ttl），返回删除条数。
// 可由后台定时任务周期调用；Admit 自身也会让过期键就地刷新，
// 所以 Sweep 主要用于控制 map 体积。
func (t *Table) Sweep(now int64) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for k, at := range t.seen {
		if now-at >= t.ttl {
			delete(t.seen, k)
			n++
		}
	}
	return n
}

// Len 返回表内条目总数（含尚未 Sweep 的过期条目）。
func (t *Table) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.seen)
}

// Active 返回当前窗口内仍有效的键数（now-at < ttl）。
func (t *Table) Active(now int64) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for _, at := range t.seen {
		if now-at < t.ttl {
			n++
		}
	}
	return n
}

// OutcomeKind 是 Deliver 的处置结果。
type OutcomeKind int

const (
	// KindWoken：去重放行且命中等待标记，已触发唤醒处理。
	KindWoken OutcomeKind = iota
	// KindDuplicate：TTL 窗口内的重复回调，被去重表压制。
	KindDuplicate
	// KindNoWaiter：去重放行但没有对应的 (TaskID, Attempt) 等待标记。
	KindNoWaiter
	// KindAlreadyWoken：等待标记已被认领（纵深防御，正常路径由去重表先行拦截）。
	KindAlreadyWoken
	// KindBadCallback：字段缺失/非法，strict 模式下在入表前拒绝。
	KindBadCallback
)

// Result 是一次回调投递的处置结果。
type Result struct {
	Kind OutcomeKind
	Key  string
	Err  error
}

// WakeFunc 是真正执行任务唤醒/处理的回调；允许并发调用，
// 调用方应保证其自身的执行语义，而“是否只调用一次”由 Manager 保证。
type WakeFunc func(Callback)

type slotKey struct {
	taskID  string
	attempt int
}

type marker struct {
	since   int64
	claimed bool
}

// Manager 把去重表与等待标记串成完整的唤醒判定：
// 先按复合键做投递幂等，再按 (TaskID, Attempt) 认领唯一等待槽位。
type Manager struct {
	table  *Table
	fields KeyField
	onWake WakeFunc

	mu      sync.Mutex
	waiters map[slotKey]*marker

	// 观测计数（原子）。
	cWoken     atomic.Int64
	cDuplicate atomic.Int64
	cNoWaiter  atomic.Int64
	cAlready   atomic.Int64
	cBad       atomic.Int64
}

// NewManager 建唤醒管理器。fields 一般传 AllFields；
// 传子集可用于在同一套代码上做缺字段消融。onWake 为实际唤醒处理函数，可为 nil。
func NewManager(ttl int64, fields KeyField, onWake WakeFunc) (*Manager, error) {
	table, err := NewTable(ttl)
	if err != nil {
		return nil, err
	}
	if fields == 0 {
		return nil, model.ErrBadOption
	}
	return &Manager{
		table:   table,
		fields:  fields,
		onWake:  onWake,
		waiters: make(map[slotKey]*marker),
	}, nil
}

// Table 暴露底层去重表（观测/清扫用）。
func (m *Manager) Table() *Table { return m.table }

// Wait 登记一个等待标记：任务 taskID 的第 attempt 次尝试开始等待外部回调。
// 同一槽位重复登记返回 model.ErrBadOption，避免标记被覆盖。
func (m *Manager) Wait(taskID string, attempt int, now int64) error {
	if taskID == "" || attempt <= 0 {
		return model.ErrBadOption
	}
	k := slotKey{taskID: taskID, attempt: attempt}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.waiters[k]; ok {
		return model.ErrBadOption
	}
	m.waiters[k] = &marker{since: now}
	return nil
}

// Waiting 返回某槽位是否仍在等待。
func (m *Manager) Waiting(taskID string, attempt int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	mk, ok := m.waiters[slotKey{taskID: taskID, attempt: attempt}]
	return ok && !mk.claimed
}

// Pending 返回当前等待中的槽位数。
func (m *Manager) Pending() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, mk := range m.waiters {
		if !mk.claimed {
			n++
		}
	}
	return n
}

// Deliver 处理一条外部回调，是唤醒判定的唯一入口。
//
// 顺序：字段校验 → 复合键原子去重 → 原子认领 (TaskID, Attempt) 等待标记 → 触发 onWake。
// 重复回调在第二步即被拦截，不会进入处理函数；并发同键回调只有一个能走到唤醒。
func (m *Manager) Deliver(cb Callback, now int64) Result {
	if err := cb.Validate(); err != nil {
		m.cBad.Add(1)
		return Result{Kind: KindBadCallback, Key: Key(cb, m.fields), Err: err}
	}

	key := Key(cb, m.fields)
	if !m.table.Admit(key, now) {
		m.cDuplicate.Add(1)
		return Result{Kind: KindDuplicate, Key: key}
	}

	k := slotKey{taskID: cb.TaskID, attempt: cb.Attempt}
	m.mu.Lock()
	mk, ok := m.waiters[k]
	if !ok {
		m.mu.Unlock()
		m.cNoWaiter.Add(1)
		return Result{Kind: KindNoWaiter, Key: key}
	}
	if mk.claimed {
		m.mu.Unlock()
		m.cAlready.Add(1)
		return Result{Kind: KindAlreadyWoken, Key: key}
	}
	mk.claimed = true
	delete(m.waiters, k) // 认领即出队：该槽位的等待结束
	m.mu.Unlock()

	m.cWoken.Add(1)
	if m.onWake != nil {
		m.onWake(cb)
	}
	return Result{Kind: KindWoken, Key: key}
}

// Counters 是处置计数快照。
type Counters struct {
	Woken     int64
	Duplicate int64
	NoWaiter  int64
	Already   int64
	Bad       int64
}

// Counters 返回计数快照。
func (m *Manager) Counters() Counters {
	return Counters{
		Woken:     m.cWoken.Load(),
		Duplicate: m.cDuplicate.Load(),
		NoWaiter:  m.cNoWaiter.Load(),
		Already:   m.cAlready.Load(),
		Bad:       m.cBad.Load(),
	}
}
