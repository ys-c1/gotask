// Package gate 的 store.go 提供可落盘、可重放的事务型存储。
//
// 一个事务（Store.Update）对应 WAL 中的一条日志：事务内的全部变更
// 要么整条落盘（提交），要么一条都不写（崩溃/回滚）。进程重启后 Open
// 重放日志，并从任务记录里的等待列表重建等待索引，不依赖任何进程内状态。
package gate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"sync"
)

// 日志操作类型。
const (
	opGateUpsert = "gate"        // 闸门记录整体覆盖
	opGateDelete = "gate_delete" // 闸门记录删除（其等待任务成为孤儿，由兜底回收）
	opTaskUpsert = "task"        // 任务记录整体覆盖
	opHoldUpsert = "hold"        // 任务持有的配额/许可登记
	opHoldDelete = "hold_delete" // 释放配额/许可
)

// GateRecord 是闸门的落盘记录。
type GateRecord struct {
	Name     string `json:"name"`
	Timeout  int    `json:"timeout"`
	OpenedAt int    `json:"opened_at"`
	Deadline int    `json:"deadline"` // OpenedAt + Timeout，入队时算死，恢复后无需重新计时
	State    string `json:"state"`    // pending | approved | rejected | expired
}

// 任务状态：waiting 为活动态，其余均为终态。
const (
	TaskWaiting  = "waiting"  // 挂在等待列表上
	TaskReleased = "released" // 闸门通过，放行
	TaskRejected = "rejected" // 闸门拒绝
	TaskExpired  = "expired"  // 闸门超时（或成为孤儿任务被兜底回收）
)

// WaitingTask 是挂在闸门上的任务记录。终态任务留痕审计，但不再占等待索引。
type WaitingTask struct {
	ID        string `json:"id"`
	GateName  string `json:"gate"`
	State     string `json:"state"`
	CreatedAt int    `json:"created_at"` // 兜底扫描按它升序回收
	Deadline  int    `json:"deadline"`   // 冗余闸门截止时刻，闸门记录缺失时仍可判定
}

// Hold 是任务等待期间持有的配额/许可。
type Hold struct {
	TaskID string `json:"task"`
	Amount int    `json:"amount"`
}

// logEntry 是一条 WAL 记录，恰好对应一个已提交事务。
type logEntry struct {
	Tx  int     `json:"tx"`
	Ops []logOp `json:"ops"`
}

type logOp struct {
	Kind string       `json:"kind"`
	Gate *GateRecord  `json:"gate,omitempty"`
	Task *WaitingTask `json:"task,omitempty"`
	Hold *Hold        `json:"hold,omitempty"`
}

// Store 是 WAL 支撑的事务型存储；零值不可用，必须经 Open 构造。
type Store struct {
	mu sync.Mutex

	path  string
	f     *os.File
	w     *bufio.Writer
	txSeq int

	gates map[string]*GateRecord
	tasks map[string]*WaitingTask
	holds map[string]*Hold
	// waitIndex 只登记 waiting 任务：gate 名 -> 任务 ID 集合。
	waitIndex map[string]map[string]struct{}
	entries   int // 已提交事务数（即 WAL 条数）
}

// Open 打开（或新建）存储并完整重放日志。
func Open(path string) (*Store, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("打开闸门存储失败: %w", err)
	}
	s := &Store{
		path:      path,
		f:         f,
		w:         bufio.NewWriter(f),
		gates:     map[string]*GateRecord{},
		tasks:     map[string]*WaitingTask{},
		holds:     map[string]*Hold{},
		waitIndex: map[string]map[string]struct{}{},
	}
	if err := s.replay(); err != nil {
		_ = f.Close()
		return nil, err
	}
	return s, nil
}

// Path 返回存储路径，供测试模拟“关掉进程再开”。
func (s *Store) Path() string { return s.path }

// Close 落盘并关闭。
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.w.Flush(); err != nil {
		return err
	}
	return s.f.Close()
}

// Tx 是事务句柄：变更先暂存，提交时一次性写 WAL。
type Tx struct {
	ops []logOp
}

// UpsertGate 登记/覆盖闸门记录。
func (tx *Tx) UpsertGate(g GateRecord) {
	tx.ops = append(tx.ops, logOp{Kind: opGateUpsert, Gate: &g})
}

// DeleteGate 删除闸门记录；仍挂在其等待列表上的任务变为孤儿，由 Sweep 回收。
func (tx *Tx) DeleteGate(name string) {
	tx.ops = append(tx.ops, logOp{Kind: opGateDelete, Gate: &GateRecord{Name: name}})
}

// UpsertTask 登记/覆盖任务记录。
func (tx *Tx) UpsertTask(t WaitingTask) {
	tx.ops = append(tx.ops, logOp{Kind: opTaskUpsert, Task: &t})
}

// UpsertHold 登记任务持有的配额/许可。
func (tx *Tx) UpsertHold(h Hold) {
	tx.ops = append(tx.ops, logOp{Kind: opHoldUpsert, Hold: &h})
}

// DeleteHold 释放任务持有的配额/许可。
func (tx *Tx) DeleteHold(taskID string) {
	tx.ops = append(tx.ops, logOp{Kind: opHoldDelete, Hold: &Hold{TaskID: taskID}})
}

// ErrCrashed 表示提交前进程崩溃（测试注入）：WAL 未写入任何内容。
var ErrCrashed = errors.New("提交前崩溃，事务整体丢失")

// Update 在一个事务内执行 fn。fn 返回错误或 panic，或 beforeCommit 返回 true，
// 都不会写 WAL，内存状态也不变。
func (s *Store) Update(fn func(tx *Tx) error) error {
	return s.update(fn, nil)
}

func (s *Store) update(fn func(tx *Tx) error, beforeCommit func() bool) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx := &Tx{}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", ErrCrashed, r)
		}
	}()
	if err = fn(tx); err != nil {
		return err
	}
	if len(tx.ops) == 0 {
		return nil // 空事务不落盘
	}
	if beforeCommit != nil && beforeCommit() {
		return ErrCrashed
	}

	s.txSeq++
	entry := logEntry{Tx: s.txSeq, Ops: tx.ops}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if _, err := s.w.Write(line); err != nil {
		return err
	}
	if err := s.w.Flush(); err != nil {
		return err
	}
	if err := s.f.Sync(); err != nil {
		return err
	}
	for _, op := range tx.ops {
		s.apply(op)
	}
	s.entries++
	return nil
}

// replay 从头重放 WAL，然后显式重建等待索引。
func (s *Store) replay() error {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var entry logEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			return fmt.Errorf("WAL 损坏于第 %d 条: %w", s.entries+1, err)
		}
		for _, op := range entry.Ops {
			s.apply(op)
		}
		s.txSeq = entry.Tx
		s.entries++
	}
	if err := sc.Err(); err != nil {
		return err
	}
	// 显式从等待列表（任务记录）重建索引，而不是信任增量过程。
	s.rebuildIndex()
	return nil
}

// apply 把一条日志操作应用到内存态。
func (s *Store) apply(op logOp) {
	switch op.Kind {
	case opGateUpsert:
		g := *op.Gate
		s.gates[g.Name] = &g
	case opGateDelete:
		delete(s.gates, op.Gate.Name)
	case opTaskUpsert:
		t := *op.Task
		if old, ok := s.tasks[t.ID]; ok {
			s.indexRemove(old)
		}
		s.tasks[t.ID] = &t
		if t.State == TaskWaiting {
			s.indexAdd(&t)
		}
	case opHoldUpsert:
		h := *op.Hold
		s.holds[h.TaskID] = &h
	case opHoldDelete:
		delete(s.holds, op.Hold.TaskID)
	}
}

func (s *Store) indexAdd(t *WaitingTask) {
	set, ok := s.waitIndex[t.GateName]
	if !ok {
		set = map[string]struct{}{}
		s.waitIndex[t.GateName] = set
	}
	set[t.ID] = struct{}{}
}

func (s *Store) indexRemove(t *WaitingTask) {
	if set, ok := s.waitIndex[t.GateName]; ok {
		delete(set, t.ID)
		if len(set) == 0 {
			delete(s.waitIndex, t.GateName)
		}
	}
}

// rebuildIndex 从任务记录全量重建等待索引：进程重启后的唯一信任源是等待列表本身。
func (s *Store) rebuildIndex() {
	s.waitIndex = map[string]map[string]struct{}{}
	for _, t := range s.tasks {
		if t.State == TaskWaiting {
			s.indexAdd(t)
		}
	}
}

// Gate 读闸门记录。
func (s *Store) Gate(name string) (GateRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gateLocked(name)
}

func (s *Store) gateLocked(name string) (GateRecord, bool) {
	g, ok := s.gates[name]
	if !ok {
		return GateRecord{}, false
	}
	return *g, true
}

// Task 读任务记录。
func (s *Store) Task(id string) (WaitingTask, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.taskLocked(id)
}

func (s *Store) taskLocked(id string) (WaitingTask, bool) {
	t, ok := s.tasks[id]
	if !ok {
		return WaitingTask{}, false
	}
	return *t, true
}

// Hold 读配额/许可持有记录。
func (s *Store) Hold(taskID string) (Hold, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.holdLocked(taskID)
}

func (s *Store) holdLocked(taskID string) (Hold, bool) {
	h, ok := s.holds[taskID]
	if !ok {
		return Hold{}, false
	}
	return *h, true
}

// WaitingByGate 返回某闸门下全部 waiting 任务，按创建时间、ID 排序保证确定性。
func (s *Store) WaitingByGate(gateName string) []WaitingTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.waitingByGateLocked(gateName)
}

// waitingByGateLocked 供事务闭包在已持锁时调用，禁止再加锁。
func (s *Store) waitingByGateLocked(gateName string) []WaitingTask {
	set := s.waitIndex[gateName]
	out := make([]WaitingTask, 0, len(set))
	for id := range set {
		out = append(out, *s.tasks[id])
	}
	sortTasks(out)
	return out
}

// AllWaiting 返回全量 waiting 任务，按创建时间升序——兜底扫描的回收顺序。
func (s *Store) AllWaiting() []WaitingTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.allWaitingLocked()
}

func (s *Store) allWaitingLocked() []WaitingTask {
	out := make([]WaitingTask, 0, len(s.tasks))
	for _, t := range s.tasks {
		if t.State == TaskWaiting {
			out = append(out, *t)
		}
	}
	sortTasks(out)
	return out
}

// LogEntries 返回已提交事务数（WAL 条数）。
func (s *Store) LogEntries() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entries
}

func sortTasks(xs []WaitingTask) {
	sort.Slice(xs, func(i, j int) bool {
		if xs[i].CreatedAt != xs[j].CreatedAt {
			return xs[i].CreatedAt < xs[j].CreatedAt
		}
		return xs[i].ID < xs[j].ID
	})
}
