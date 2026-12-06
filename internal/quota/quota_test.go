package quota

import "testing"

func TestBorrowCapped(t *testing.T) {
	g := map[string]*Group{
		"batch":  {Name: "batch", Limit: 100, Used: 90},
		"online": {Name: "online", Limit: 20, Used: 0},
	}
	n, err := TryBorrow(g, "batch", "online", 30)
	if err != nil || n != 10 {
		t.Fatalf("借调应被剩余额度截断：n=%d err=%v", n, err)
	}
	if g["online"].Limit != 30 {
		t.Fatalf("借入方上限未增加：%d", g["online"].Limit)
	}
}

func TestReclaimWhenRunning(t *testing.T) {
	g := map[string]*Group{
		"batch":  {Name: "batch", Limit: 110, Used: 110},
		"online": {Name: "online", Limit: 30, Used: 0},
	}
	if n := Reclaim(g, "batch", "online", 10, true); n != 0 {
		t.Fatalf("仍在跑时应归还 0，实为 %d", n)
	}
	if n := Reclaim(g, "batch", "online", 10, false); n != 10 {
		t.Fatalf("应归还 10，实为 %d", n)
	}
}

func TestPickHealthy(t *testing.T) {
	pts := []Snapshot{{At: 1, Healthy: false}, {At: 5, Healthy: true}, {At: 3, Healthy: true}}
	got, ok := Pick(pts)
	if !ok || got.At != 5 {
		t.Fatalf("应选最近健康点：%+v", got)
	}
	if _, ok := Pick([]Snapshot{{At: 1}}); ok {
		t.Fatal("没有健康点时应返回 false")
	}
}
