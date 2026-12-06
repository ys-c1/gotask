// Package comp 记副作用原始值，提供幂等、保序的补偿。
package comp

import "errors"

var (
	ErrDuplicate = errors.New("效果重复应用或重复补偿")
	ErrNegative  = errors.New("库存会变成负数")
	ErrOrder     = errors.New("补偿顺序颠倒")
	ErrUnknown   = errors.New("效果未登记")
)

// Effect 是一次已落地的副作用，记录的是改变前的原始值而非增量。
type Effect struct {
	ID     string
	Key    string
	Before int
	After  int
	Undone bool
}

// Stock 是带台账的库存：补偿把值恢复到 Before，而不是减去增量。
type Stock struct {
	qty     map[string]int
	effects map[string]*Effect
	order   map[string][]string // 每个键的落库顺序，用于保序补偿
}

// NewStock 用初始值建库存。
func NewStock(initial map[string]int) *Stock {
	s := &Stock{qty: map[string]int{}, effects: map[string]*Effect{}, order: map[string][]string{}}
	for k, v := range initial {
		s.qty[k] = v
	}
	return s
}

// Value 返回当前库存。
func (s *Stock) Value(key string) int { return s.qty[key] }

// Apply 登记一次改动，记录原始值；同一效果只能应用一次。
func (s *Stock) Apply(id, key string, delta int) error {
	if _, ok := s.effects[id]; ok {
		return ErrDuplicate
	}
	before := s.qty[key]
	after := before + delta
	if after < 0 {
		return ErrNegative
	}
	s.qty[key] = after
	s.effects[id] = &Effect{ID: id, Key: key, Before: before, After: after}
	s.order[key] = append(s.order[key], id)
	return nil
}

// Compensate 回退一次效果：恢复到原始值，且只回退一次。
// 同一键上后落库的效果未回退时，拒绝先回退前一个效果。
// 返回是否真的执行了回退，重复补偿返回 false。
func (s *Stock) Compensate(id string) (bool, error) {
	e, ok := s.effects[id]
	if !ok {
		return false, ErrUnknown
	}
	if e.Undone {
		return false, nil
	}
	tail := s.order[e.Key]
	found := false
	for i, got := range tail {
		if got != id {
			continue
		}
		found = true
		for _, after := range tail[i+1:] {
			if !s.effects[after].Undone {
				return false, ErrOrder
			}
		}
		break
	}
	if !found {
		return false, ErrUnknown
	}
	s.qty[e.Key] = e.Before
	e.Undone = true
	return true, nil
}
