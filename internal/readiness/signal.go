// 就绪信号：可重复投递，调度侧按幂等处理。
package readiness

import (
	"fmt"

	"gotask/internal/model"
)

// Signal 是上游落库后发出的就绪信号。
type Signal struct {
	ID       string // 幂等键，同一 (Source, Batch) 的重投使用相同 ID
	Source   string
	Batch    string
	IssuedAt int // 上游发出时刻
}

// Log 是调度侧的信号接收日志，按 ID 去重。
type Log struct {
	seen map[string]Signal
}

// NewLog 建信号日志。
func NewLog() *Log { return &Log{seen: map[string]Signal{}} }

// Receive 接收一次信号投递，返回 dup 表示这是重复投递。
// 重复投递不改变任何状态、不重复触发：先到先得，后续重投一律识别为 dup。
func (l *Log) Receive(s Signal) (dup bool, err error) {
	if s.ID == "" || s.Source == "" || s.Batch == "" {
		return false, fmt.Errorf("%w: 信号缺少幂等键或来源", model.ErrBadOption)
	}
	if l.seen == nil {
		l.seen = map[string]Signal{}
	}
	if _, ok := l.seen[s.ID]; ok {
		return true, nil
	}
	l.seen[s.ID] = s
	return false, nil
}

// Has 判断某上游某批次的就绪信号是否已收到（含历史重投）。
func (l *Log) Has(source, batch string) bool {
	for _, s := range l.seen {
		if s.Source == source && s.Batch == batch {
			return true
		}
	}
	return false
}

// Len 返回已去重的信号条数。
func (l *Log) Len() int { return len(l.seen) }
