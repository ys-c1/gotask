// Package quota 做分组配额与借调回收。
package quota

import "gotask/internal/model"

// Group 是一个配额组。
type Group struct {
	Name  string
	Limit int
	Used  int
}

// TryBorrow 从 from 借给 to，返回是否成功与借到的量。
func TryBorrow(groups map[string]*Group, from, to string, amount int) (int, error) {
	f, ok := groups[from]
	if !ok {
		return 0, model.ErrBadOption
	}
	t, ok := groups[to]
	if !ok {
		return 0, model.ErrBadOption
	}
	if amount <= 0 {
		return 0, model.ErrBadOption
	}
	free := f.Limit - f.Used
	if free < amount {
		amount = free
	}
	if amount <= 0 {
		return 0, nil
	}
	f.Used += amount
	t.Limit += amount
	return amount, nil
}

// Reclaim 归还借调额度；调用方仍在跑时只归还空闲部分。
func Reclaim(groups map[string]*Group, from, to string, amount int, stillRunning bool) int {
	f, ok1 := groups[from]
	t, ok2 := groups[to]
	if !ok1 || !ok2 || amount <= 0 {
		return 0
	}
	if stillRunning {
		spare := f.Used - f.Limit
		if spare < 0 {
			spare = 0
		}
		if amount > spare {
			amount = spare
		}
	}
	f.Used -= amount
	t.Limit -= amount
	return amount
}

// Snapshot 是恢复点。
type Snapshot struct {
	At      int
	Healthy bool
	Size    int
}

// Pick 选恢复点：优先最近的健康点，健康点没有时返回 false。
func Pick(points []Snapshot) (Snapshot, bool) {
	best := Snapshot{}
	found := false
	for _, p := range points {
		if !p.Healthy {
			continue
		}
		if !found || p.At > best.At {
			best = p
			found = true
		}
	}
	return best, found
}
