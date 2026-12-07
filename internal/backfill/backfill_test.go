package backfill

import "testing"

func TestNewPlanAndNext(t *testing.T) {
	p, err := NewPlan(10, 4)
	if err != nil {
		t.Fatal(err)
	}
	cs := p.Chunks()
	if len(cs) != 3 || cs[2].To != 9 {
		t.Fatalf("分片不对：%v", cs)
	}
	done := map[Range]bool{cs[0]: true}
	nxt, ok := p.Next(done)
	if !ok || nxt.From != 4 {
		t.Fatalf("下一段应为 4：%v", nxt)
	}
}

func TestOverlapAndMerge(t *testing.T) {
	if !Overlap(Range{0, 3}, Range{3, 5}) {
		t.Fatal("边界相接应有重叠")
	}
	if Overlap(Range{0, 2}, Range{4, 5}) {
		t.Fatal("不相交不应重叠")
	}
	got, ok := Merge(Range{0, 2}, Range{3, 5})
	if !ok || got.To != 5 {
		t.Fatalf("相邻应可合并：%v %v", got, ok)
	}
	if _, ok := Merge(Range{0, 2}, Range{9, 10}); ok {
		t.Fatal("远离不应合并")
	}
}

func TestRejectBadPlan(t *testing.T) {
	if _, err := NewPlan(10, 0); err == nil {
		t.Fatal("分片为 0 应报错")
	}
}
