// 双向兼容与回滚窗口。
package dataversion

import "gotask/internal/model"

// RollbackWindow 是允许回退的次版本跨度：从当前版本起，旧 W 个次版本以内必须仍可读取新数据。
type RollbackWindow struct {
	Major int
	// Min 是仍在回滚窗口内的最低次版本，例如窗口 W=2、当前 2.6，则 Min=4。
	Min int
}

// NewRollbackWindow 按当前版本与窗口宽度建窗口，W 至少为 1，否则没有可回滚版本。
func NewRollbackWindow(cur Version, width int) (RollbackWindow, error) {
	if width <= 0 || cur.Minor-width < 0 {
		return RollbackWindow{}, model.ErrBadOption
	}
	return RollbackWindow{Major: cur.Major, Min: cur.Minor - width}, nil
}

// Contains 判断数据版本是否落在回滚窗口内。
func (w RollbackWindow) Contains(v Version) bool {
	if v.Major != w.Major {
		return false
	}
	return v.Minor >= w.Min
}

// Compatible 是单向判定：高版本任务能读低版本数据，反之不行。
// 这正是“新版本能读旧数据、旧版本读不了新数据”的现状，保留原语义供对比。
//
// Bidirectional 是双向判定：任务与数据主版本相同，且双方都落在回滚窗口内。
// 与单向不同，数据版本允许高于任务版本——窗口内高版本写入的数据由字段保留机制
// （Deprecated/Tightened 字段不提前物理删除）保证老任务仍可读，这正是回滚的前提。
func Bidirectional(task Version, w RollbackWindow, data Version) bool {
	if task.Major != data.Major || data.Major != w.Major {
		return false
	}
	return w.Contains(task) && w.Contains(data)
}

// Rollbackable 判定能否从 cur 回退到 target：主版本相同、target 在窗口内。
func Rollbackable(cur Version, w RollbackWindow, target Version) bool {
	if cur.Major != target.Major || target.Major != w.Major {
		return false
	}
	return target.Minor <= cur.Minor && target.Minor >= w.Min
}

// Support 是一个任务实例可读的数据版本区间 [Lo, Hi]，同主版本连续段。
type Support struct {
	Major int
	Lo    int
	Hi    int
}

// NewSupport 建读取区间，非法（跨段或上下界颠倒）返回错误。
func NewSupport(lo, hi Version) (Support, error) {
	if lo.Major != hi.Major || Compare(lo, hi) > 0 {
		return Support{}, model.ErrBadOption
	}
	return Support{Major: lo.Major, Lo: lo.Minor, Hi: hi.Minor}, nil
}

// Contains 判断数据版本是否在任务的读取区间内。
func (s Support) Contains(v Version) bool {
	if v.Major != s.Major {
		return false
	}
	return v.Minor >= s.Lo && v.Minor <= s.Hi
}
