// Package flow 的 quota_window.go 管按时段变化的下游配额。
//
// 下游配额不是一个常数：白天与夜间给的额度不同。TimeTable 用一串按
// 起始时刻排序的窗口描述一天（或任意整数时间轴）上的配额曲线，QuotaAt
// 给出任一时刻生效的配额，供限流器热更新取用。
package flow

import "gotask/internal/model"

// Window 是一段配额窗口：[Start, 下一个窗口 Start) 内配额为 Quota。
// Start 用整数时刻表示，单位由调用方约定（秒、分钟或小时均可）。
type Window struct {
	Start int
	Quota int
}

// TimeTable 是按时段变化的配额表。
type TimeTable struct {
	windows []Window // 已按 Start 升序排列，首项视为循环周期的起点
	period  int      // 一个完整周期的长度；<=0 表示不循环、时间轴无限延伸
}

// NewTimeTable 建配额表。
//
// windows 至少一个、配额必须为正、起始时刻不得为负；period>0 时启用循环，
// 要求每个窗口起点都落在 [0, period) 内。构造时会自动按 Start 排序。
func NewTimeTable(windows []Window, period int) (*TimeTable, error) {
	if len(windows) == 0 || period < 0 {
		return nil, model.ErrBadOption
	}
	ws := make([]Window, len(windows))
	copy(ws, windows)
	for i := range ws {
		if ws[i].Quota <= 0 || ws[i].Start < 0 {
			return nil, model.ErrBadOption
		}
		if period > 0 && ws[i].Start >= period {
			return nil, model.ErrBadOption
		}
	}
	// 插入排序即可，窗口数量通常是个位数。
	for i := 1; i < len(ws); i++ {
		for j := i; j > 0 && ws[j-1].Start > ws[j].Start; j-- {
			ws[j-1], ws[j] = ws[j], ws[j-1]
		}
	}
	// 排序后起点不得重复。
	for i := 1; i < len(ws); i++ {
		if ws[i].Start == ws[i-1].Start {
			return nil, model.ErrBadOption
		}
	}
	return &TimeTable{windows: ws, period: period}, nil
}

// QuotaAt 返回时刻 now 生效的配额。
//
// 循环表先把 now 折回一个周期内；非循环表里早于首个窗口的时刻非法，
// 晚于最后一个窗口起点的时刻沿用最后一个窗口的配额。
func (t *TimeTable) QuotaAt(now int) (int, error) {
	if now < 0 {
		return 0, model.ErrBadOption
	}
	at := now
	if t.period > 0 {
		at = now % t.period
	}
	// 命中“起点 <= at”的最后一个窗口。
	active := -1
	for i, w := range t.windows {
		if w.Start <= at {
			active = i
		} else {
			break
		}
	}
	if active < 0 {
		// 非循环且 now 早于首个窗口起点：无生效配额。
		return 0, model.ErrBadOption
	}
	return t.windows[active].Quota, nil
}

// NextChangeAt 返回严格晚于 now 的下一次配额切换时刻，以及切换后的配额。
// 没有下一次切换（非循环且已在最后窗口）时返回 ok=false。供调度器在
// 切换点触发一次 UpdateQuota，实现“到点调额”。
func (t *TimeTable) NextChangeAt(now int) (at, quota int, ok bool) {
	if now < 0 {
		return 0, 0, false
	}
	if t.period > 0 {
		base := now - now%t.period // 当前周期起点
		for _, w := range t.windows {
			if base+w.Start > now {
				return base + w.Start, w.Quota, true
			}
		}
		// 当前周期内没有更晚的窗口，切换点在下一周期的首个窗口。
		return base + t.period + t.windows[0].Start, t.windows[0].Quota, true
	}
	for _, w := range t.windows {
		if w.Start > now {
			return w.Start, w.Quota, true
		}
	}
	return 0, 0, false
}

// Period 返回周期长度，0 表示不循环。
func (t *TimeTable) Period() int { return t.period }
