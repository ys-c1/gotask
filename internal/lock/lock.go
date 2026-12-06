// Package lock 把"判重 + 执行"收进同一临界区，并给出互斥键与业务批次号。
package lock

import (
	"errors"
	"fmt"
	"strings"
	"sync"
)

var (
	// ErrHeld 表示同一互斥键已被他人持有，调用方应放弃本次执行。
	ErrHeld = errors.New("互斥键已被占用")
	// ErrLost 表示摘除时键已易主（心跳丢失后被接管），调用方不应继续执行。
	ErrLost = errors.New("互斥键已易主")
)

// ExitKind 是摘除原因；不同原因对应不同连接状态。
type ExitKind int

const (
	// Done 正常完成：主动摘除，连接完好。
	Done ExitKind = iota
	// Quit 执行者主动退出（取消、拒绝、中断）：主动摘除，连接完好。
	Quit
	// HeartbeatLost 心跳丢失：连接状态不明，不可本地自证，必须由租约判定过期。
	HeartbeatLost
)

// ---------------------------------------------------------------------------
// 互斥键
// ---------------------------------------------------------------------------

// Key 是互斥键的字段集合，语义是"一次业务操作的身份"：
//
//	Task   任务类型/处理器名        —— 同批同单上的不同动作必须分开
//	Batch  业务批次号（开批分配）    —— 不同批次可并行；同一批次的各入口取值必须相同
//	Unit   处理单元（单据号/分片号） —— 同批内不同单据必须分开
//
// 必须出现、且不能出现的字段见 Key 文档下文的证明与 key_test.go：
//   - 必需：Task、Batch、Unit。任一路入口少带一个，同一操作在两路的键就不同，
//     互斥表认不出是同一操作，该类任务必然重新双跑。
//   - 禁止：触发来源（定时/手动）、尝试次数、时间戳。它们会让同一操作的重入
//     拿到不同的键，等价于没加锁；时间戳也不能当批次号（同一时刻多个批次、
//     补跑复用旧时刻都会算出错误批次）。
type Key struct {
	Task  string
	Batch string
	Unit  string
}

// Fields 返回参与互斥的字段顺序，供文档与断言使用。
func Fields() []string { return []string{"Task", "Batch", "Unit"} }

// String 编码互斥键。长度前缀保证对字段元组是单射（无拼接歧义）。
func (k Key) String() string { return encode(k.Task, k.Batch, k.Unit) }

// Validate 校验必填字段；缺字段必须显式失败，不能静默成一种键。
func (k Key) Validate() error {
	switch {
	case k.Task == "":
		return errors.New("互斥键缺 Task")
	case k.Batch == "":
		return errors.New("互斥键缺 Batch")
	case k.Unit == "":
		return errors.New("互斥键缺 Unit")
	}
	return nil
}

// encode 把任意字段子集长度前缀编码；供 String 与"缺字段"证明复用。
func encode(fields ...string) string {
	var b strings.Builder
	for _, f := range fields {
		fmt.Fprintf(&b, "%d:%s", len(f), f)
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// 批次号
// ---------------------------------------------------------------------------

// ErrNoBatch 表示批次号为空。
var ErrNoBatch = errors.New("批次号不能为空")

// Generator 生成业务批次号。不使用时间戳：同一时刻可能有多个批次，
// 补跑/重放也会复用旧时刻，时间戳会把不同批次算成同一个键。
// 真实实现应在开批时持久化到批次表并随单据下发；这里用进程内单调计数器演示。
type Generator struct {
	mu   sync.Mutex
	line string
	seq  uint64
}

// NewGenerator 建批次号生成器，line 是业务线标识（租户/计划/账期）。
func NewGenerator(line string) (*Generator, error) {
	if line == "" {
		return nil, errors.New("业务线为空")
	}
	return &Generator{line: line}, nil
}

// Next 返回新批次号 <line>/<n>，由业务在开批时调用一次并落库。
func (g *Generator) Next() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.seq++
	return fmt.Sprintf("%s/%d", g.line, g.seq)
}

// ---------------------------------------------------------------------------
// 互斥表 / 临界区
// ---------------------------------------------------------------------------

// Table 是互斥表。多进程部署时把 held 换成带租约的分布式存储，
// 语义不变：加锁成功即拥有"判重 + 执行"的独占权。
type Table struct {
	mu    sync.Mutex
	held  map[string]string // 已编码互斥键 -> 持有者连接 ID
	lease func(batch string) (release func(), err error)
}

// New 建互斥表；批次租约默认由进程内空实现承担。
func New() *Table { return &Table{held: map[string]string{}} }

// NewWithLease 建互斥表并注入批次租约：同批次串行、不同批次并行。
func NewWithLease(lease func(batch string) (release func(), err error)) *Table {
	t := New()
	t.lease = lease
	return t
}

// Held 返回互斥键当前持有者，用于观测连接状态。
func (t *Table) Held(k Key) (holder string, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	holder, ok = t.held[k.String()]
	return holder, ok
}

// Run 在同一临界区内完成"判重 + 执行"：
//
//	加批次租约 -> 加互斥键 -> 调 fn -> 按退出原因摘除 -> 释放租约
//
// fn 内先判重、未完成才执行；返回 ran 表示本次真的执行了。
// ErrHeld 表示他路持锁，本次让出，绝不能"等锁释放后再跑一遍"。
func (t *Table) Run(batch, holder string, k Key, fn func() (execute bool, err error)) (bool, error) {
	if err := k.Validate(); err != nil {
		return false, err
	}
	if err := t.checkBatch(batch, k); err != nil {
		return false, err
	}
	key := k.String()

	rel, err := t.acquireBatch(batch)
	if err != nil {
		return false, err
	}
	defer rel()

	if err := t.acquire(key, holder); err != nil {
		return false, err
	}

	kind := Quit
	defer func() { _ = t.release(key, holder, kind) }()

	execute, err := fn()
	if execute {
		kind = Done
		return true, err
	}
	return false, err
}

// Acquire 直接在存储层加锁，key 为已编码的互斥键。
// Run 是其带校验的封装；分布式后端只需实现这一层语义。
func (t *Table) Acquire(batch, key, holder string) error {
	if batch == "" {
		return ErrNoBatch
	}
	rel, err := t.acquireBatch(batch)
	if err != nil {
		return err
	}
	defer rel()
	return t.acquire(key, holder)
}

// ReleaseKey 按编码键摘除，语义同 Release。
func (t *Table) ReleaseKey(key, holder string, kind ExitKind) error {
	return t.release(key, holder, kind)
}

// Release 摘除互斥键。心跳丢失时不主动摘除，返回 ErrLost。
func (t *Table) Release(k Key, holder string, kind ExitKind) error {
	return t.release(k.String(), holder, kind)
}

func (t *Table) acquire(key, holder string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if prev, ok := t.held[key]; ok {
		return fmt.Errorf("%w: %s 由 %s 持有", ErrHeld, key, prev)
	}
	t.held[key] = holder
	return nil
}

func (t *Table) release(key, holder string, kind ExitKind) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	cur, ok := t.held[key]
	if !ok {
		return ErrLost // 已被摘除，且可能已被接管
	}
	if cur != holder {
		return ErrLost // 连接/看守者已易主
	}
	if kind == HeartbeatLost {
		// 不能凭"我认为我丢了心跳"删除记录：必须由租约/存储侧判定过期，
		// 否则会删掉接管者的锁，第三方随即拿到锁 → 再次双跑。
		return ErrLost
	}
	delete(t.held, key)
	return nil
}

func (t *Table) checkBatch(batch string, k Key) error {
	if batch == "" {
		return ErrNoBatch
	}
	if batch != k.Batch {
		return fmt.Errorf("批次号 %q 与互斥键批次 %q 不一致", batch, k.Batch)
	}
	return nil
}

func (t *Table) acquireBatch(batch string) (func(), error) {
	if t.lease == nil {
		return func() {}, nil
	}
	return t.lease(batch)
}
