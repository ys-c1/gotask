// Package order 做基于事件时间戳的乱序重排。
//
// 背景：支付事件可能先于创建事件到达，无缓冲直接按到达顺序驱动状态机会
// 收到非法转移而报错，任务卡死。这里用一个有上限的等待窗口吸收乱序：
//   - 按事件时间戳（Event.Seq）对齐水位线，绝不按到达时间排序；
//   - 事件在放行前只留在内存队列里，不先落库；
//   - 迟到超过窗口的事件直接返回 model.ErrLate，由上游补发，不无限等待。
package order

import (
	"sort"

	"gotask/internal/model"
)

// Event 是待排序的事件。Seq 为事件时间戳（同一 Key 内单调递增），
// Arrive 为到达处理节点的墙钟时间，单位由调用方统一约定。
type Event struct {
	Key    string
	Seq    int
	Arrive int
}

// Buffer 是每个实体（Key）独立的重排等待窗口。
type Buffer struct {
	window    int
	emitted   map[string]int // 每个 Key 已放行的最大时间戳（水位线）
	maxSeen   map[string]int // 每个 Key 曾经见到的最大时间戳（含排队中）
	pending   map[string][]Event
}

// NewBuffer 建等待窗口，window 为可吸收的最大乱序跨度（事件时间戳单位）。
func NewBuffer(window int) (*Buffer, error) {
	if window <= 0 {
		return nil, model.ErrBadOption
	}
	return &Buffer{
		window:  window,
		emitted: map[string]int{},
		maxSeen: map[string]int{},
		pending: map[string][]Event{},
	}, nil
}

// Push 收一个事件并立即尝试放行。
//
// 事件先按事件时间戳插入内存队列，绝不先落库。两类事件直接判迟到，
// 返回 model.ErrLate、不进队列，交给上游补发：
//   - 时间戳不大于已放行水位线（含重复补发）；
//   - 与该 Key 已见最大时间戳的跨度超过窗口，等再久也追不上。
//
// 放行从队首（最小时间戳）开始，满足任一条件即放行，保证严格按时间戳顺序：
//   - 事件时间条件：队首比已见最大值落后至少一个窗口（maxSeen-Sqe >= W），
//     说明更大的事件都已见到，后续不可能再来更早的事件；
//   - 墙钟条件：队首已经等了完整一个窗口（now-Arrive >= W），等待有上限。
func (b *Buffer) Push(ev Event, now int) ([]Event, error) {
	if wm, ok := b.emitted[ev.Key]; ok && ev.Seq <= wm {
		return nil, model.ErrLate
	}
	if max, ok := b.maxSeen[ev.Key]; ok && max-ev.Seq > b.window {
		return nil, model.ErrLate
	}

	qs := b.pending[ev.Key]
	qs = append(qs, ev)
	// 按事件时间戳插入有序位置；同时间戳保持到达顺序。
	i := sort.Search(len(qs)-1, func(i int) bool { return qs[i].Seq > ev.Seq })
	if i < len(qs)-1 {
		copy(qs[i+1:], qs[i:])
		qs[i] = ev
	}
	b.pending[ev.Key] = qs
	if max, ok := b.maxSeen[ev.Key]; !ok || ev.Seq > max {
		b.maxSeen[ev.Key] = ev.Seq
	}

	return b.Drain(now), nil
}

// Drain 推进所有 Key 的水位线，放行当前可放行的事件。
// 返回值按 Key、再按事件时间戳排序；未放行的事件继续留在内存队列。
func (b *Buffer) Drain(now int) []Event {
	var out []Event
	for key, qs := range b.pending {
		keep := qs[:0]
		wm, haveWM := b.emitted[key]
		max := b.maxSeen[key]
		for len(qs) > 0 {
			head := qs[0]
			byEventTime := max-head.Seq >= b.window
			byWallClock := now-head.Arrive >= b.window
			if haveWM && head.Seq <= wm {
				// 理论上 Push 已拦住，这里防御性跳过。
				qs = qs[1:]
				continue
			}
			if !byEventTime && !byWallClock {
				break // 队首都不能放，后面的更不能放
			}
			out = append(out, head)
			wm, haveWM = head.Seq, true
			qs = qs[1:]
		}
		b.emitted[key] = wm
		keep = append(keep, qs...)
		if len(keep) == 0 {
			delete(b.pending, key)
		} else {
			b.pending[key] = keep
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Key != out[j].Key {
			return out[i].Key < out[j].Key
		}
		return out[i].Seq < out[j].Seq
	})
	return out
}

// Pending 返回排队中的事件数：这些事件只在内存队列里，尚未落库。
func (b *Buffer) Pending() int {
	n := 0
	for _, qs := range b.pending {
		n += len(qs)
	}
	return n
}

// Window 返回窗口上限。
func (b *Buffer) Window() int { return b.window }
