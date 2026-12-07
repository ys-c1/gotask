// 字段生命周期、废弃标注与体积核算。
package dataversion

import (
	"sort"

	"gotask/internal/model"
)

// 字段生命周期状态。
//
//	Active    正常读写
//	Deprecated 已标注废弃版本，仍双写，老任务必须能读到
//	Tightened 已收紧：停止新数据写入，仅保留给窗口内的老任务读取
//	Removed   已物理删除，任何版本都不再可见
const (
	Active     = "active"
	Deprecated = "deprecated"
	Tightened  = "tightened"
	Removed    = "removed"
)

// Field 是一条数据字段的生命周期标注。零值 Version 表示该阶段未设置。
//
//	Introduced 字段引入版本
//	DeprecatedAt 可废弃版本：从该版本起标注废弃，标注后才能进入收紧，删除前必须先标注
//	TightenAt  收紧版本：停止写入，只保留给回滚窗口内的老任务读取
//	RemoveAt   可删除版本：到该版本物理删除；收紧到删除之间至少留一个回滚窗口
type Field struct {
	Name         string
	Bytes        int // 单条记录中该字段占用的字节
	Introduced   Version
	DeprecatedAt Version
	TightenAt    Version
	RemoveAt     Version
}

// StateAt 返回字段在 at 版本所处的状态。
func (f Field) StateAt(at Version) (string, error) {
	if at.Major != f.Introduced.Major {
		return "", model.ErrBadOption
	}
	switch {
	case f.RemoveAt != zeroVer() && Compare(at, f.RemoveAt) >= 0:
		return Removed, nil
	case f.TightenAt != zeroVer() && Compare(at, f.TightenAt) >= 0:
		return Tightened, nil
	case f.DeprecatedAt != zeroVer() && Compare(at, f.DeprecatedAt) >= 0:
		return Deprecated, nil
	case Compare(at, f.Introduced) >= 0:
		return Active, nil
	default:
		return "", model.ErrBadOption
	}
}

func zeroVer() Version { return Version{} }

// Registry 是一份字段台账，是“字段可废弃版本”的唯一登记处。
type Registry struct {
	window RollbackWindow
	fields map[string]Field
}

// NewRegistry 建台账并校验生命周期标注：
//   - 引入 < 废弃 < 收紧 < 删除，每个阶段都不能跳；
//   - 没有标注废弃版本的字段永远删不掉；
//   - 收紧到删除必须覆盖至少一个完整回滚窗口，一步到位会打断老任务。
func NewRegistry(w RollbackWindow, fields []Field) (*Registry, error) {
	r := &Registry{window: w, fields: map[string]Field{}}
	for _, f := range fields {
		if f.Name == "" || f.Bytes < 0 || f.Introduced.Major != w.Major {
			return nil, model.ErrBadOption
		}
		if _, dup := r.fields[f.Name]; dup {
			return nil, model.ErrBadOption
		}
		if f.Introduced == zeroVer() {
			return nil, model.ErrBadOption
		}
		if f.DeprecatedAt != zeroVer() {
			if Compare(f.DeprecatedAt, f.Introduced) <= 0 {
				return nil, model.ErrBadOption
			}
		}
		if f.TightenAt != zeroVer() {
			if f.DeprecatedAt == zeroVer() || Compare(f.TightenAt, f.DeprecatedAt) <= 0 {
				return nil, model.ErrBadOption // 未标注废弃就收紧，不允许
			}
		}
		if f.RemoveAt != zeroVer() {
			if f.TightenAt == zeroVer() {
				return nil, model.ErrBadOption // 一步到位删除会打断老任务
			}
			if Compare(f.RemoveAt, f.TightenAt) <= 0 {
				return nil, model.ErrBadOption
			}
			// 收紧到物理删除至少跨一个次版本，给老任务留一轮迁移时间。
			if f.RemoveAt.Minor-f.TightenAt.Minor < 1 {
				return nil, model.ErrBadOption
			}
		}
		r.fields[f.Name] = f
	}
	return r, nil
}

// Window 返回台账绑定的回滚窗口。
func (r *Registry) Window() RollbackWindow { return r.window }

// Field 按名取字段。
func (r *Registry) Field(name string) (Field, bool) {
	f, ok := r.fields[name]
	return f, ok
}

// RetainedFor 列出回滚到 target 时必须保留的字段：target 版本已引入、且尚未物理删除的字段。
// 这些字段就是双向兼容要保留的字段清单，缺一个老任务就读不动新数据。
// 结果按引入版本、字段名排序，保证清单稳定可核对。
func (r *Registry) RetainedFor(target Version) ([]Field, error) {
	if !r.window.Contains(target) {
		return nil, model.ErrOutsideWindow
	}
	var out []Field
	for _, f := range r.fields {
		if Compare(target, f.Introduced) < 0 {
			continue
		}
		if f.RemoveAt != zeroVer() && Compare(target, f.RemoveAt) >= 0 {
			continue
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool {
		if c := Compare(out[i].Introduced, out[j].Introduced); c != 0 {
			return c < 0
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// SizeAt 核算 at 版本每条记录的字段体积，按生命周期状态拆分。
func (r *Registry) SizeAt(at Version) (SizeBreakdown, error) {
	if at.Major != r.window.Major {
		return SizeBreakdown{}, model.ErrBadOption
	}
	var b SizeBreakdown
	b.ByState = map[string]int{}
	for _, f := range r.fields {
		if Compare(at, f.Introduced) < 0 {
			continue
		}
		st, err := f.StateAt(at)
		if err != nil {
			return SizeBreakdown{}, err
		}
		if st == Removed {
			continue // 物理删除后不再占用记录体积
		}
		b.ByState[st] += f.Bytes
		b.Total += f.Bytes
	}
	return b, nil
}

// SizeBreakdown 是体积核算结果。
type SizeBreakdown struct {
	Total   int
	ByState map[string]int
}

// PurgedTooEarly 判断字段是否被提前物理删除：回滚发生时（cur）字段已到删除点，
// 而回滚目标 target 仍在使用它（target 早于删除版本），老任务将读不到该字段。
func PurgedTooEarly(f Field, cur, target Version) bool {
	if f.RemoveAt == zeroVer() || Compare(target, f.Introduced) < 0 {
		return false
	}
	return Compare(cur, f.RemoveAt) >= 0 && Compare(target, f.RemoveAt) < 0
}

// DueForRemoval 返回 at 版本已到删除点、可以安全物理删除的字段名。
func (r *Registry) DueForRemoval(at Version) []string {
	var out []string
	for _, f := range r.fields {
		if f.RemoveAt != zeroVer() && Compare(at, f.RemoveAt) >= 0 {
			out = append(out, f.Name)
		}
	}
	return out
}
