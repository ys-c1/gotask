// Package dlq 是补偿失败的死信队列。
//
// 硬性约束：死信在人工处理（Resolve）之前不得被任何清理操作删除，
// 包括 Purge 与队列容量截断；清理只作用于已处理条目。
package dlq

import (
	"fmt"
	"sync"

	"gotask/internal/dag"
)

// 处理状态。
const (
	StatusOpen     = "open"     // 待人工处理
	StatusResolved = "resolved" // 已人工处理，可清理
)

// Entry 是一条死信。
type Entry struct {
	ID       string
	RunID    string
	Step     string
	Action   string
	Reason   string
	Status   string
	Resolved string // 人工处理结论
}

// Queue 是死信队列。
type Queue struct {
	mu      sync.Mutex
	entries []Entry
	seq     int
}

// New 建空队列。
func New() *Queue { return &Queue{} }

// Enqueue 把补偿报告中的死信逐条入队，已存在的同 run+step 待处理条目不重复入队。
func (q *Queue) Enqueue(items []dag.DLQEntry) []Entry {
	q.mu.Lock()
	defer q.mu.Unlock()
	var added []Entry
	for _, item := range items {
		if q.hasOpen(item.RunID, item.Step) {
			continue
		}
		q.seq++
		e := Entry{
			ID:     fmt.Sprintf("dlq-%d", q.seq),
			RunID:  item.RunID,
			Step:   item.Step,
			Action: item.Action,
			Reason: item.Reason,
			Status: StatusOpen,
		}
		q.entries = append(q.entries, e)
		added = append(added, e)
	}
	return added
}

func (q *Queue) hasOpen(runID, step string) bool {
	for _, e := range q.entries {
		if e.RunID == runID && e.Step == step && e.Status == StatusOpen {
			return true
		}
	}
	return false
}

// Open 返回所有待人工处理的死信。
func (q *Queue) Open() []Entry {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []Entry
	for _, e := range q.entries {
		if e.Status == StatusOpen {
			out = append(out, e)
		}
	}
	return out
}

// Resolve 标记一条死信已人工处理并记录结论。未找到或已处理返回错误。
func (q *Queue) Resolve(id, conclusion string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.entries {
		if q.entries[i].ID == id {
			if q.entries[i].Status != StatusOpen {
				return fmt.Errorf("死信 %s 已处理，不能重复处理", id)
			}
			q.entries[i].Status = StatusResolved
			q.entries[i].Resolved = conclusion
			return nil
		}
	}
	return fmt.Errorf("死信 %s 不存在", id)
}

// Purge 清理已人工处理的条目；待处理条目一律保留，返回删除条数。
// 这是唯一的删除入口，保证人工处理前的死信不会被清掉。
func (q *Queue) Purge() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	kept := q.entries[:0]
	n := 0
	for _, e := range q.entries {
		if e.Status == StatusResolved {
			n++
			continue
		}
		kept = append(kept, e)
	}
	q.entries = kept
	return n
}

// Len 返回总条目数；OpenLen 返回待处理条目数。
func (q *Queue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.entries)
}

// OpenLen 返回待人工处理的条目数。
func (q *Queue) OpenLen() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := 0
	for _, e := range q.entries {
		if e.Status == StatusOpen {
			n++
		}
	}
	return n
}
