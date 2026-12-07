// Package dataversion 管任务与数据的版本兼容。
package dataversion

import (
	"fmt"

	"gotask/internal/model"
)

// Version 是两级版本号。
type Version struct {
	Major int
	Minor int
}

// String 返回 "主.次" 形式的版本号。
func (v Version) String() string { return fmt.Sprintf("%d.%d", v.Major, v.Minor) }

// Compare 返回 -1/0/1。
func Compare(a, b Version) int {
	if a.Major != b.Major {
		if a.Major < b.Major {
			return -1
		}
		return 1
	}
	if a.Minor != b.Minor {
		if a.Minor < b.Minor {
			return -1
		}
		return 1
	}
	return 0
}

// Compatible 判断任务能否读取该数据版本：主版本必须相同，次版本需不低于数据版本。
func Compatible(task, data Version) bool {
	if task.Major != data.Major {
		return false
	}
	return task.Minor >= data.Minor
}

// Window 返回一组版本支持的区间下界与上界（主版本相同的连续段）。
func Window(vs []Version) (Version, Version, bool) {
	if len(vs) == 0 {
		return Version{}, Version{}, false
	}
	lo, hi := vs[0], vs[0]
	for _, v := range vs {
		if Compare(v, lo) < 0 {
			lo = v
		}
		if Compare(v, hi) > 0 {
			hi = v
		}
	}
	if lo.Major != hi.Major {
		return Version{}, Version{}, false
	}
	return lo, hi, true
}

// MinUpgrade 返回从 from 升到 to 至少需要跨几个次版本，主版本不同返回错误。
func MinUpgrade(from, to Version) (int, error) {
	if from.Major != to.Major {
		return 0, model.ErrBadOption
	}
	if to.Minor <= from.Minor {
		return 0, nil
	}
	return to.Minor - from.Minor, nil
}
