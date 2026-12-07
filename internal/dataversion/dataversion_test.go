package dataversion

import "testing"

func TestCompatible(t *testing.T) {
	if !Compatible(Version{2, 3}, Version{2, 1}) {
		t.Fatal("高次版本应能读低次版本")
	}
	if Compatible(Version{2, 1}, Version{2, 3}) {
		t.Fatal("低次版本不应读高次版本")
	}
	if Compatible(Version{3, 0}, Version{2, 9}) {
		t.Fatal("主版本不同不应兼容")
	}
}

func TestWindow(t *testing.T) {
	lo, hi, ok := Window([]Version{{2, 1}, {2, 4}, {2, 2}})
	if !ok || lo.Minor != 1 || hi.Minor != 4 {
		t.Fatalf("区间不对：%v %v %v", lo, hi, ok)
	}
	if _, _, ok := Window([]Version{{2, 1}, {3, 0}}); ok {
		t.Fatal("跨主版本应返回 false")
	}
}

func TestMinUpgrade(t *testing.T) {
	if n, err := MinUpgrade(Version{1, 1}, Version{1, 4}); err != nil || n != 3 {
		t.Fatalf("升级跨度不对：%d %v", n, err)
	}
	if _, err := MinUpgrade(Version{1, 1}, Version{2, 0}); err == nil {
		t.Fatal("跨主版本应报错")
	}
}
