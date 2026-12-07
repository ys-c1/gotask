// Package backfill 做回填分片、续跑与重叠检测。
package backfill

import "gotask/internal/model"

// Range 是闭区间。
type Range struct {
	From int
	To   int
}

// Plan 是一组回填分片。
type Plan struct {
	chunks []Range
}

// NewPlan 把 [0,total) 按 chunk 切成若干段。
func NewPlan(total, chunk int) (*Plan, error) {
	if total < 0 || chunk <= 0 {
		return nil, model.ErrBadOption
	}
	p := &Plan{}
	for from := 0; from < total; from += chunk {
		to := from + chunk - 1
		if to >= total {
			to = total - 1
		}
		p.chunks = append(p.chunks, Range{From: from, To: to})
	}
	return p, nil
}

// Chunks 返回分片列表。
func (p *Plan) Chunks() []Range { return append([]Range(nil), p.chunks...) }

// Next 返回第一个未完成的段。
func (p *Plan) Next(done map[Range]bool) (Range, bool) {
	for _, r := range p.chunks {
		if !done[r] {
			return r, true
		}
	}
	return Range{}, false
}

// Overlap 判断两段是否相交。
func Overlap(a, b Range) bool {
	return a.From <= b.To && b.From <= a.To
}

// Merge 合并相邻或重叠的两段，不相邻返回 false。
func Merge(a, b Range) (Range, bool) {
	if !Overlap(a, b) && a.To+1 != b.From && b.To+1 != a.From {
		return Range{}, false
	}
	lo, hi := a.From, a.To
	if b.From < lo {
		lo = b.From
	}
	if b.To > hi {
		hi = b.To
	}
	return Range{From: lo, To: hi}, true
}
