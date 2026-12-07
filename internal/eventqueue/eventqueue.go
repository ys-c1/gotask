// Package eventqueue 是可按业务时间重排的事件队列。
//
// 入队顺序不等于出队顺序：出队先按业务时间（BizTime）升序，
// 同一业务时间再按优先级降序，最后按到达顺序先来先出。
// 迟到的旧事件入队后会自然排到队首之前，不需要调用方补偿。
package eventqueue

import (
	"container/heap"
	"errors"
)

// ErrBadItem 表示事件缺少业务键或主题。
var ErrBadItem = errors.New("事件缺少业务键或主题")

// Item 是队列中的一个事件。
type Item struct {
	Key       string // 业务键，供幂等或去重
	Topic     string
	BizTime   int64  // 业务发生时间，决定出队顺序
	ArrivedAt int64  // 实际到达时间，仅用于审计和迟到的度量
	Priority  int    // 同一业务时间下越大越先出队
	Seq       uint64 // 入队序号，由队列分配，保证同业务同优先级按到达顺序
}

// byBiz 是 container/heap 的实际载体：最小堆按业务时间升序，
// 同一业务时间按优先级降序、到达序号升序。
type byBiz []*Item

func (h byBiz) Len() int { return len(h) }

func (h byBiz) Less(i, j int) bool {
	a, b := h[i], h[j]
	if a.BizTime != b.BizTime {
		return a.BizTime < b.BizTime
	}
	if a.Priority != b.Priority {
		return a.Priority > b.Priority
	}
	return a.Seq < b.Seq
}

func (h byBiz) Swap(i, j int) { h[i], h[j] = h[j], h[i] }

func (h *byBiz) Push(x any) { *h = append(*h, x.(*Item)) }

func (h *byBiz) Pop() any {
	old := *h
	n := len(old)
	it := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	return it
}

// Queue 是按业务时间排序的事件队列。
type Queue struct {
	h   byBiz
	seq uint64
}

// New 建空队列。
func New() *Queue {
	q := &Queue{}
	heap.Init(&q.h)
	return q
}

// Len 返回积压数量。
func (q *Queue) Len() int { return q.h.Len() }

// Push 入队，队列内部保持业务时间顺序。缺少键或主题返回错误。
func (q *Queue) Push(it Item) (Item, error) {
	if it.Key == "" || it.Topic == "" {
		return Item{}, ErrBadItem
	}
	q.seq++
	it.Seq = q.seq
	heap.Push(&q.h, &it)
	return it, nil
}

// Peek 返回下一个应处理的事件，不摘除。
func (q *Queue) Peek() (Item, bool) {
	if q.h.Len() == 0 {
		return Item{}, false
	}
	return *q.h[0], true
}

// Pop 摘除并返回下一个应处理的事件。
func (q *Queue) Pop() (Item, bool) {
	if q.h.Len() == 0 {
		return Item{}, false
	}
	it := heap.Pop(&q.h).(*Item)
	return *it, true
}

// Sorted 返回当前队列中的全部事件按出队顺序的副本，供观测与持久化。
func (q *Queue) Sorted() []Item {
	h := make(byBiz, len(q.h))
	for i, it := range q.h {
		cp := *it
		h[i] = &cp
	}
	heap.Init(&h)
	out := make([]Item, 0, len(h))
	for h.Len() > 0 {
		out = append(out, *heap.Pop(&h).(*Item))
	}
	return out
}

// Newest 返回队列中最新的业务时间及是否存在。
func (q *Queue) Newest() (int64, bool) {
	if q.h.Len() == 0 {
		return 0, false
	}
	newest := q.h[0].BizTime
	for _, it := range q.h {
		if it.BizTime > newest {
			newest = it.BizTime
		}
	}
	return newest, true
}

// Late 返回迟到量：队列中最新的业务时间减该事件的业务时间；不迟到返回 0。
// 用于打点观测“按到达顺序处理会乱序多少”，不改变排序本身。
func (q *Queue) Late(it Item) int64 {
	newest, ok := q.Newest()
	if !ok || newest <= it.BizTime {
		return 0
	}
	return newest - it.BizTime
}
