// Package audit 提供只追加、带哈希链的审批审计日志。
//
// 每条事件记录前一条事件的哈希，任何插入、删除、改写都会让 Verify 失败。
// 批量审批中“权限校验一次、规则逐条执行、每条通过/阻断/失败/回滚”
// 都落这条链，作为“批量必须逐条跑规则”的可证明证据。
package audit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"time"
)

// Event 是一条审计事件。
type Event struct {
	Seq    uint64 `json:"seq"`
	Time   int64  `json:"time"`
	Actor  string `json:"actor"`
	Action string `json:"action"`
	Target string `json:"target"`
	Detail string `json:"detail"`
	Prev   string `json:"prevHash"`
	Hash   string `json:"hash"`
}

// Log 是线程安全的只追加哈希链日志。
type Log struct {
	mu     sync.Mutex
	events []Event
	clock  func() int64
}

// New 建日志，时间取毫秒墙钟。
func New() *Log {
	return &Log{clock: func() int64 { return time.Now().UnixMilli() }}
}

// NewWithClock 建日志并注入时钟（测试用）。
func NewWithClock(clock func() int64) *Log {
	if clock == nil {
		clock = func() int64 { return time.Now().UnixMilli() }
	}
	return &Log{clock: clock}
}

// Append 追加一条事件并封口哈希，返回封口后的事件。
func (l *Log) Append(actor, action, target, detail string) Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	prev := ""
	if n := len(l.events); n > 0 {
		prev = l.events[n-1].Hash
	}
	e := Event{
		Seq:    uint64(len(l.events) + 1),
		Time:   l.clock(),
		Actor:  actor,
		Action: action,
		Target: target,
		Detail: detail,
		Prev:   prev,
	}
	e.Hash = Seal(e)
	l.events = append(l.events, e)
	return e
}

// Seal 计算事件的链上哈希（不含 Hash 字段本身）。
func Seal(e Event) string {
	raw := fmt.Sprintf("%d|%d|%s|%s|%s|%s|%s",
		e.Seq, e.Time, e.Actor, e.Action, e.Target, e.Detail, e.Prev)
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// Verify 从头校验哈希链与序号连续性；发现首个断链返回错误。
func (l *Log) Verify() error {
	l.mu.Lock()
	events := append([]Event(nil), l.events...)
	l.mu.Unlock()

	prev := ""
	for i, e := range events {
		if e.Seq != uint64(i+1) {
			return fmt.Errorf("审计链序号断裂：位置 %d 期望 %d 实得 %d", i, i+1, e.Seq)
		}
		if e.Prev != prev {
			return fmt.Errorf("审计链前向哈希不匹配：seq=%d action=%s", e.Seq, e.Action)
		}
		if Seal(e) != e.Hash {
			return fmt.Errorf("审计事件哈希被篡改：seq=%d action=%s", e.Seq, e.Action)
		}
		prev = e.Hash
	}
	return nil
}

// Events 返回事件副本。
func (l *Log) Events() []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Event(nil), l.events...)
}

// Len 返回事件条数。
func (l *Log) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.events)
}

// CountAction 统计某 action 的事件数。
func (l *Log) CountAction(action string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, e := range l.events {
		if e.Action == action {
			n++
		}
	}
	return n
}
